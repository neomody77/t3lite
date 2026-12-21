package system

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const managedArchiveLimit = 128 * 1024 * 1024

func managedRelativePath(value string) (string, error) {
	if value == "" || strings.ContainsAny(value, "\\\x00:") || strings.HasPrefix(value, "/") {
		return "", fmt.Errorf("unsafe archive path")
	}
	clean := path.Clean(value)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("unsafe archive path")
	}
	return clean, nil
}
func (s *Service) managedReceiptPath(id string) string {
	return filepath.Join("userdata", "cache", "acp-registry", "go-binary-installs", id+".json")
}

// PreparedAgent returns an installation receipt for the host's provider executable resolver.
func (s *Service) PreparedAgent(id string) (Object, error) {
	if !registryAgentID.MatchString(id) {
		return nil, registryError("agent_not_found", "Invalid ACP agent ID.")
	}
	root, e := os.OpenRoot(s.config.BaseDir)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	b, e := root.ReadFile(s.managedReceiptPath(id))
	if e != nil {
		return nil, e
	}
	var receipt Object
	if json.Unmarshal(b, &receipt) != nil || receipt["agentId"] != id {
		return nil, registryError("archive_invalid", "Invalid Go-managed ACP installation receipt.")
	}
	return receipt, nil
}
func (s *Service) prepareManagedAgent(ctx context.Context, p Object) (Object, error) {
	s.cleanupMu.Lock()
	defer s.cleanupMu.Unlock()
	id := text(p["agentId"])
	if !registryAgentID.MatchString(id) {
		return nil, registryError("agent_not_found", "Invalid ACP agent ID.")
	}
	index, e := s.registryIndex(ctx)
	if e != nil {
		return nil, e
	}
	var agent Object
	for _, v := range asArray(index["agents"]) {
		if obj(v)["id"] == id {
			agent = obj(v)
			break
		}
	}
	if agent == nil {
		return nil, registryError("agent_not_found", "The ACP registry agent was not found.")
	}
	version := text(agent["version"])
	if version == "" || len(version) > 128 || strings.ContainsAny(version, "/\\\x00") || version == "." || version == ".." {
		return nil, registryError("archive_invalid", "Invalid ACP registry version.")
	}
	targetOS := map[string]string{"darwin": "darwin", "linux": "linux", "windows": "windows"}[runtime.GOOS]
	arch := map[string]string{"arm64": "aarch64", "amd64": "x86_64"}[runtime.GOARCH]
	target := obj(obj(obj(agent["distribution"])["binary"])[targetOS+"-"+arch])
	if target == nil && runtime.GOOS == "windows" && runtime.GOARCH == "arm64" {
		target = obj(obj(obj(agent["distribution"])["binary"])["windows-x86_64"])
	}
	if target == nil {
		if obj(obj(agent["distribution"])["npx"]) != nil || obj(obj(agent["distribution"])["uvx"]) != nil {
			return nil, registryError("runner_unavailable", "This agent requires an npm/uv managed installation operation from the Go host.")
		}
		return nil, registryError("unsupported_platform", "No compatible ACP registry binary is available for this host.")
	}
	command, e := managedRelativePath(text(target["cmd"]))
	if e != nil || command == "." {
		return nil, registryError("archive_invalid", "The ACP executable path is unsafe.")
	}
	if receipt, err := s.PreparedAgent(id); err == nil && receipt["version"] == version && receipt["command"] == command && (text(target["sha256"]) == "" || strings.EqualFold(text(receipt["sha256"]), text(target["sha256"]))) {
		rel := filepath.Join(text(receipt["installRoot"]), command)
		root, err := os.OpenRoot(s.config.BaseDir)
		if err == nil {
			info, statErr := root.Lstat(rel)
			root.Close()
			if statErr == nil && info.Mode().IsRegular() {
				return Object{"agentId": id, "version": version, "distribution": "binary", "prepared": true}, nil
			}
		}
	}
	archiveURL, e := url.Parse(text(target["archive"]))
	if e != nil || archiveURL.Host == "" || archiveURL.User != nil || (archiveURL.Scheme != "https" && !(s.config.RegistryURL != "" && archiveURL.Scheme == "http" && (archiveURL.Hostname() == "127.0.0.1" || archiveURL.Hostname() == "::1" || archiveURL.Hostname() == "localhost"))) {
		return nil, registryError("download_failed", "ACP binary archives must use HTTPS without embedded credentials.")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	request, e := http.NewRequestWithContext(ctx, http.MethodGet, archiveURL.String(), nil)
	if e != nil {
		return nil, registryError("download_failed", "Invalid ACP archive URL.")
	}
	response, e := s.httpClient().Do(request)
	if e != nil {
		return nil, registryError("download_failed", "Could not download the ACP binary archive.")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, registryError("download_failed", fmt.Sprintf("ACP binary download returned HTTP %d.", response.StatusCode))
	}
	data, e := io.ReadAll(io.LimitReader(response.Body, managedArchiveLimit+1))
	if e != nil || len(data) > managedArchiveLimit {
		return nil, registryError("archive_invalid", "The ACP archive is unreadable or larger than 128 MiB.")
	}
	digest := sha256.Sum256(data)
	if expected := text(target["sha256"]); expected != "" && !strings.EqualFold(expected, hex.EncodeToString(digest[:])) {
		return nil, registryError("checksum_mismatch", "ACP download did not match its declared SHA-256.")
	}
	root, e := os.OpenRoot(s.config.BaseDir)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	relative := filepath.Join("tools", "go-acp-registry", id, version+"-"+rand.Text())
	if e = root.MkdirAll(relative, 0700); e != nil {
		return nil, registryError("install_failed", e.Error())
	}
	success := false
	defer func() {
		if !success {
			_ = root.RemoveAll(relative)
		}
	}()
	staging, e := root.OpenRoot(relative)
	if e != nil {
		return nil, registryError("install_failed", e.Error())
	}
	defer staging.Close()
	extracted := int64(0)
	count := 0
	write := func(name string, reader io.Reader, size int64, dir bool) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		name, e := managedRelativePath(name)
		if e != nil {
			return e
		}
		count++
		if count > 10000 {
			return fmt.Errorf("ACP archive exceeds 10,000 entries")
		}
		if dir || name == "." {
			return staging.MkdirAll(name, 0700)
		}
		if size < 0 || size > managedArchiveLimit || extracted+size > 2*managedArchiveLimit {
			return fmt.Errorf("ACP archive exceeds extraction limit")
		}
		extracted += size
		if e := staging.MkdirAll(filepath.Dir(name), 0700); e != nil {
			return e
		}
		f, e := staging.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		written, e := io.Copy(f, io.LimitReader(reader, size+1))
		ce := f.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
		if written != size {
			return fmt.Errorf("ACP archive size mismatch")
		}
		return nil
	}
	archivePath := strings.ToLower(archiveURL.Path)
	switch {
	case strings.HasSuffix(archivePath, ".zip"):
		reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		e = err
		if err == nil {
			for _, file := range reader.File {
				if file.Mode()&os.ModeSymlink != 0 || (!file.Mode().IsRegular() && !file.FileInfo().IsDir()) {
					e = fmt.Errorf("ACP archives cannot contain links or special files")
					break
				}
				if file.UncompressedSize64 > managedArchiveLimit {
					e = fmt.Errorf("ACP archive entry exceeds extraction limit")
					break
				}
				r, err := file.Open()
				if err != nil {
					e = err
					break
				}
				e = write(file.Name, r, int64(file.UncompressedSize64), file.FileInfo().IsDir())
				r.Close()
				if e != nil {
					break
				}
			}
		}
	case strings.HasSuffix(archivePath, ".tar.gz") || strings.HasSuffix(archivePath, ".tgz") || strings.HasSuffix(archivePath, ".tar.bz2") || strings.HasSuffix(archivePath, ".tar"):
		var compressed io.Reader = bytes.NewReader(data)
		if strings.HasSuffix(archivePath, ".gz") || strings.HasSuffix(archivePath, ".tgz") {
			r, err := gzip.NewReader(compressed)
			e = err
			if err == nil {
				defer r.Close()
				compressed = r
			}
		} else if strings.HasSuffix(archivePath, ".bz2") {
			compressed = bzip2.NewReader(compressed)
		}
		if e == nil {
			reader := tar.NewReader(compressed)
			for {
				header, err := reader.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					e = err
					break
				}
				if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA && header.Typeflag != tar.TypeDir {
					e = fmt.Errorf("ACP archives cannot contain links or special files")
					break
				}
				e = write(header.Name, reader, header.Size, header.Typeflag == tar.TypeDir)
				if e != nil {
					break
				}
			}
		}
	default:
		e = write(command, bytes.NewReader(data), int64(len(data)), false)
	}
	if e != nil {
		return nil, registryError("archive_invalid", e.Error())
	}
	info, e := staging.Lstat(command)
	if e != nil || !info.Mode().IsRegular() {
		return nil, registryError("archive_invalid", "ACP archive did not contain its declared executable.")
	}
	if e = staging.Chmod(command, 0700); e != nil {
		return nil, registryError("install_failed", e.Error())
	}
	receipt := Object{"agentId": id, "version": version, "distribution": "binary", "installRoot": relative, "command": command, "executablePath": filepath.Join(s.config.BaseDir, relative, command), "sha256": hex.EncodeToString(digest[:]), "prepared": true}
	b, _ := json.Marshal(receipt)
	receiptPath := s.managedReceiptPath(id)
	if e = root.MkdirAll(filepath.Dir(receiptPath), 0700); e == nil {
		e = root.WriteFile(receiptPath, b, 0600)
	}
	if e != nil {
		return nil, registryError("install_failed", e.Error())
	}
	success = true
	return Object{"agentId": id, "version": version, "distribution": "binary", "prepared": true}, nil
}
func (s *Service) uninstallManagedAgent(ctx context.Context, p Object) (Object, error) {
	s.cleanupMu.Lock()
	defer s.cleanupMu.Unlock()
	id := text(p["agentId"])
	if !registryAgentID.MatchString(id) {
		return nil, registryError("agent_not_found", "Invalid ACP agent ID.")
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	receipt, e := s.PreparedAgent(id)
	if os.IsNotExist(e) {
		return Object{"agentId": id, "removed": false}, nil
	}
	if e != nil {
		return nil, e
	}
	relative := text(receipt["installRoot"])
	expected := filepath.Join("tools", "go-acp-registry", id) + string(filepath.Separator)
	if !strings.HasPrefix(relative, expected) || !withinBase(filepath.Join(s.config.BaseDir, "tools", "go-acp-registry", id), filepath.Join(s.config.BaseDir, relative)) {
		return nil, registryError("archive_invalid", "The installation receipt does not identify a Go-owned agent directory.")
	}
	root, e := os.OpenRoot(s.config.BaseDir)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	if e = root.RemoveAll(relative); e != nil {
		return nil, registryError("install_failed", e.Error())
	}
	if e = root.Remove(s.managedReceiptPath(id)); e != nil {
		return nil, registryError("install_failed", e.Error())
	}
	return Object{"agentId": id, "removed": true}, nil
}
