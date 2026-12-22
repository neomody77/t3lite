package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/t3tools/t3-tailcat/mobile"
	"github.com/tailscale/tailcat"
)

type secretStore struct {
	mu   sync.Mutex
	path string
	data map[string]string
}

func openSecretStore(dir string) (*secretStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("chmod data directory: %w", err)
	}
	storePath := filepath.Join(dir, "tailcat-store.json")
	data := make(map[string]string)
	raw, err := os.ReadFile(storePath)
	if err == nil {
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &data); err != nil {
				return nil, fmt.Errorf("parse secret store: %w", err)
			}
		}
		_ = os.Chmod(storePath, 0o600)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read secret store: %w", err)
	}
	return &secretStore{path: storePath, data: data}, nil
}

func (s *secretStore) Get(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[key]
	return v, ok
}

func (s *secretStore) Set(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = value
	return s.persistLocked()
}

func (s *secretStore) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[key]; !ok {
		return nil
	}
	delete(s.data, key)
	return s.persistLocked()
}

func (s *secretStore) persistLocked() error {
	encoded, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".tailcat-store-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func makeStaticHandler(webDir string) (http.Handler, error) {
	rootAbs, err := filepath.Abs(webDir)
	if err != nil {
		return nil, err
	}
	rootResolved, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		rootResolved = rootAbs
	}
	indexPath := filepath.Join(rootResolved, "index.html")
	if info, err := os.Stat(indexPath); err != nil || info.IsDir() {
		return nil, fmt.Errorf("missing index.html in web dir %s", rootResolved)
	}
	rootPrefix := rootResolved + string(filepath.Separator)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		rawPath := r.URL.Path
		if strings.ContainsRune(rawPath, '\x00') {
			http.NotFound(w, r)
			return
		}
		// Reject raw traversal segments before path.Clean collapses them.
		for _, seg := range strings.Split(rawPath, "/") {
			if seg == ".." {
				http.NotFound(w, r)
				return
			}
		}
		cleaned := path.Clean("/" + rawPath)
		if cleaned == "/" {
			w.Header().Set("Cache-Control", "no-store")
			http.ServeFile(w, r, indexPath)
			return
		}
		rel := strings.TrimPrefix(cleaned, "/")
		candidate := filepath.Join(rootResolved, filepath.FromSlash(rel))
		if !strings.HasPrefix(candidate, rootPrefix) {
			http.NotFound(w, r)
			return
		}
		if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
			if !strings.HasPrefix(resolved, rootPrefix) {
				http.NotFound(w, r)
				return
			}
			if info, err := os.Stat(resolved); err == nil && !info.IsDir() {
				if strings.HasPrefix(cleaned, "/assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else if cleaned == "/index.html" || cleaned == "/t3lite-assets-sw.js" {
					w.Header().Set("Cache-Control", "no-store")
				}
				http.ServeFile(w, r, resolved)
				return
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		// Missing asset requests should 404 rather than returning HTML.
		if strings.HasPrefix(cleaned, "/assets/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFile(w, r, indexPath)
	}), nil
}

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcResponse struct {
	ID     json.RawMessage `json:"id"`
	Result any             `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

type rpcServer struct {
	store     *secretStore
	ota       *otaManager
	mu        sync.Mutex
	handles   map[string]bool
	writeMu   sync.Mutex
	out       io.Writer
	closeHook func()
}

func (r *rpcServer) closeAllHandles() {
	mobile.CloseAll()
	r.mu.Lock()
	clear(r.handles)
	r.mu.Unlock()
}

func newRPCServer(store *secretStore, out io.Writer) *rpcServer {
	return &rpcServer{
		store:   store,
		handles: make(map[string]bool),
		out:     out,
	}
}

func (r *rpcServer) writeJSON(v any) {
	encoded, err := json.Marshal(v)
	if err != nil {
		return
	}
	encoded = append(encoded, '\n')
	r.writeMu.Lock()
	_, _ = r.out.Write(encoded)
	r.writeMu.Unlock()
}

func describeTailcatAddress(address string) (any, error) {
	if len(address) > 16384 || !strings.HasPrefix(address, "tc") {
		return nil, errors.New("invalid tailcat address")
	}
	ci, err := tailcat.ParseAddr(tailcat.Addr(address))
	if err != nil {
		return nil, errors.New("invalid tailcat address")
	}
	if len(ci.Region) > 0 && ci.Region[0] != nil {
		region := ci.Region[0]
		for _, node := range region.Nodes {
			if node != nil && strings.TrimSpace(node.HostName) != "" {
				return strings.TrimSpace(node.HostName), nil
			}
		}
		if code := strings.TrimSpace(region.RegionCode); code != "" {
			return code, nil
		}
		if name := strings.TrimSpace(region.RegionName); name != "" {
			return name, nil
		}
	}
	if ci.RegionID > 0 {
		return fmt.Sprintf("DERP #%d", ci.RegionID), nil
	}
	return nil, nil
}

func (r *rpcServer) dispatch(method string, rawParams json.RawMessage) (any, error) {
	switch method {
	case "tailcat.createIdentity":
		return mobile.CreateIdentity()

	case "tailcat.open":
		var params struct {
			Address    string `json:"address"`
			RemotePort int    `json:"remotePort"`
			Identity   string `json:"identity"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return nil, errors.New("invalid tailcat.open params")
		}
		encoded, err := mobile.Open(params.Address, params.RemotePort, params.Identity)
		if err != nil {
			return nil, err
		}
		var result struct {
			Handle      string `json:"handle"`
			HTTPBaseURL string `json:"httpBaseUrl"`
		}
		if err := json.Unmarshal([]byte(encoded), &result); err != nil {
			return nil, errors.New("invalid tailcat open response")
		}
		r.mu.Lock()
		r.handles[result.Handle] = true
		r.mu.Unlock()
		return result, nil

	case "tailcat.close":
		var params struct {
			Handle string `json:"handle"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return nil, errors.New("invalid tailcat.close params")
		}
		err := mobile.Close(params.Handle)
		r.mu.Lock()
		delete(r.handles, params.Handle)
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return true, nil

	case "tailcat.isHandleOpen":
		var params struct {
			Handle string `json:"handle"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return nil, errors.New("invalid tailcat.isHandleOpen params")
		}
		r.mu.Lock()
		open := r.handles[params.Handle]
		r.mu.Unlock()
		return open, nil

	case "tailcat.path":
		var params struct {
			Handle string `json:"handle"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return nil, errors.New("invalid tailcat.path params")
		}
		encoded, err := mobile.Path(params.Handle)
		if err != nil {
			return nil, err
		}
		var result map[string]any
		if err := json.Unmarshal([]byte(encoded), &result); err != nil {
			return nil, errors.New("invalid tailcat path response")
		}
		return result, nil

	case "tailcat.closeAll":
		r.closeAllHandles()
		return true, nil

	case "tailcat.describeAddress":
		var params struct {
			Address string `json:"address"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return nil, errors.New("invalid tailcat.describeAddress params")
		}
		return describeTailcatAddress(params.Address)

	case "secrets.get":
		var params struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil || params.Key == "" {
			return nil, errors.New("invalid secrets.get params")
		}
		val, ok := r.store.Get(params.Key)
		if !ok {
			return nil, nil
		}
		return val, nil

	case "secrets.set":
		var params struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil || params.Key == "" {
			return nil, errors.New("invalid secrets.set params")
		}
		if err := r.store.Set(params.Key, params.Value); err != nil {
			return nil, err
		}
		return true, nil

	case "secrets.delete":
		var params struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(rawParams, &params); err != nil || params.Key == "" {
			return nil, errors.New("invalid secrets.delete params")
		}
		if err := r.store.Delete(params.Key); err != nil {
			return nil, err
		}
		return true, nil

	case "webUpdate.getState":
		if r.ota == nil {
			return disabledOTAState(), nil
		}
		return r.ota.GetState(), nil

	case "webUpdate.check":
		if r.ota == nil {
			return disabledOTAState(), nil
		}
		var params struct {
			AutoDownload bool `json:"autoDownload"`
			Quiet        bool `json:"quiet"`
		}
		if len(rawParams) > 0 && string(rawParams) != "null" {
			if err := json.Unmarshal(rawParams, &params); err != nil {
				return nil, errors.New("invalid webUpdate.check params")
			}
		}
		return r.ota.Check(context.Background(), params.AutoDownload, params.Quiet)

	case "webUpdate.download":
		if r.ota == nil {
			return nil, errors.New("web updates are unavailable")
		}
		return r.ota.Download(context.Background())

	case "webUpdate.apply":
		if r.ota == nil {
			return nil, errors.New("web updates are unavailable")
		}
		return r.ota.Apply(r.closeAllHandles)

	case "webUpdate.resetToBundled":
		if r.ota == nil {
			return nil, errors.New("web updates are unavailable")
		}
		return r.ota.ResetToBundled(r.closeAllHandles)

	default:
		return nil, fmt.Errorf("unknown method: %s", method)
	}
}

func (r *rpcServer) handleLine(line []byte) {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return
	}
	res, err := r.dispatch(req.Method, req.Params)
	resp := rpcResponse{ID: req.ID}
	if err != nil {
		resp.Error = err.Error()
	} else {
		resp.Result = res
	}
	r.writeJSON(resp)
}

func main() {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve home dir: %v\n", err)
		os.Exit(1)
	}
	webDir := flag.String("web-dir", "", "bundled static web directory")
	dataDir := flag.String("data-dir", filepath.Join(home, "Library", "Application Support", "T3Lite"), "private data directory")
	port := flag.Int("port", 49371, "loopback web server port (0 for ephemeral)")
	updateURL := flag.String("update-url", "", "optional self-hosted macOS web OTA manifest URL")
	allowLocalHTTP := flag.Bool("allow-local-http", false, "allow loopback HTTP update URLs for local testing")
	flag.Parse()

	store, err := openSecretStore(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open secret store: %v\n", err)
		os.Exit(1)
	}

	rpc := newRPCServer(store, os.Stdout)
	var httpServer *http.Server
	webURL := ""
	if *webDir != "" {
		otaMgr, handler, err := newOTAManager(otaConfig{
			bundledWebDir:  *webDir,
			dataDir:        *dataDir,
			updateURL:      *updateURL,
			allowLocalHTTP: *allowLocalHTTP,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "static handler: %v\n", err)
			os.Exit(1)
		}
		otaMgr.setOnState(func(state otaStateSnapshot) {
			rpc.writeJSON(map[string]any{
				"event": "webUpdate.state",
				"state": state,
			})
		})
		rpc.ota = otaMgr
		listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", *port))
		if err != nil {
			fmt.Fprintf(os.Stderr, "listen loopback: %v\n", err)
			os.Exit(1)
		}
		httpServer = &http.Server{Handler: handler}
		webURL = fmt.Sprintf("http://%s/", listener.Addr().String())
		go func() {
			if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				fmt.Fprintf(os.Stderr, "http server error: %v\n", err)
			}
		}()
	}

	rpc.writeJSON(map[string]any{
		"event":  "ready",
		"webUrl": webURL,
	})

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	stdinDone := make(chan struct{})
	var wg sync.WaitGroup
	go func() {
		defer close(stdinDone)
		reader := bufio.NewReader(os.Stdin)
		for {
			line, err := reader.ReadBytes('\n')
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				wg.Add(1)
				go func(payload []byte) {
					defer wg.Done()
					rpc.handleLine(payload)
				}([]byte(trimmed))
			}
			if err != nil {
				return
			}
		}
	}()

	select {
	case <-stdinDone:
	case <-sigCh:
	}

	mobile.CloseAll()
	if httpServer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = httpServer.Shutdown(ctx)
		cancel()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(1 * time.Second):
	}
}
