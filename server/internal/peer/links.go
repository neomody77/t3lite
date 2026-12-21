package peer

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"t3lite.local/server/internal/store"
)

func isLoopback(host string) bool {
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
func isTailnet(host string) bool {
	host = strings.ToLower(strings.Trim(host, "[]"))
	if strings.HasSuffix(host, ".ts.net") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if v := ip.To4(); v != nil {
		return v[0] == 100 && v[1] >= 64 && v[1] <= 127
	}
	_, network, _ := net.ParseCIDR("fd7a:115c:a1e0::/48")
	return network.Contains(ip)
}
func peerOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", failure("unreachable", "That address is not an http or https address.")
	}
	origin := u.Scheme + "://" + u.Host
	if u.Scheme == "http" && !isLoopback(u.Hostname()) && !isTailnet(u.Hostname()) {
		return "", failure("unreachable", origin+" is plain http, which would send the link's credentials unencrypted. Use its https address, or its Tailscale address.")
	}
	return origin, nil
}
func (s *Service) timeout(origin string) time.Duration {
	if u, e := url.Parse(origin); e == nil && isLoopback(u.Hostname()) && s.cfg.ProbeTimeout > 3*time.Second {
		return 3 * time.Second
	}
	return s.cfg.ProbeTimeout
}
func (s *Service) jsonRequest(ctx context.Context, method, endpoint string, body []byte, contentType, token string, out any) (int, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return 0, nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/json")
	response, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return response.StatusCode, response.Header, nil
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, (16<<20)+1))
	if err != nil || len(raw) > 16<<20 {
		return response.StatusCode, response.Header, errors.New("peer response is incomplete or too large")
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return response.StatusCode, response.Header, errors.New("peer response shape is invalid")
	}
	return response.StatusCode, response.Header, nil
}
func (s *Service) probe(ctx context.Context, origin string) (descriptor, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout(origin))
	defer cancel()
	var peer descriptor
	status, _, err := s.jsonRequest(ctx, "GET", origin+"/.well-known/t3/environment", nil, "", "", &peer)
	if err != nil {
		if status != 0 && ctx.Err() == nil {
			return peer, failure("not_a_t3_environment", origin+" answered, but not as a T3Lite environment this version understands.")
		}
		return peer, failure("unreachable", origin+" did not answer as a T3Lite environment.")
	}
	if status != 200 || peer.EnvironmentID == "" || peer.Label == "" || peer.ServerVersion == "" || text(peer.Platform["os"]) == "" || text(peer.Platform["arch"]) == "" || peer.Capabilities == nil {
		return peer, failure("not_a_t3_environment", origin+" answered, but not as a T3Lite environment this version understands.")
	}
	return peer, nil
}
func compatible(peer descriptor) bool {
	return peer.Protocol == 2 && peer.Capabilities["mcpModeLimitHeader"] && peer.Capabilities["linkFence"]
}
func incompatible(label string) error {
	return failure("incompatible", label+" runs a T3Lite version that cannot keep a linked agent's limits. Update it, then link again.")
}
func (s *Service) linkSignIn(ctx context.Context, origin string, in CreateInput) (string, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*s.timeout(origin))
	defer cancel()
	fail := func(status int, err error) error {
		if err != nil {
			if status != 0 && ctx.Err() == nil {
				return failure("incompatible", "The peer answered the sign-in in a shape this version cannot read.")
			}
			return failure("unreachable", origin+" stopped answering while linking.")
		}
		if status == 400 || status == 401 || status == 403 {
			return failure("pairing_rejected", "The peer refused the sign-in. Check the pairing code and requested access.")
		}
		return failure("incompatible", "The peer does not provide a compatible OAuth sign-in flow.")
	}
	var registered struct {
		ClientID string `json:"client_id"`
	}
	status, _, err := s.jsonRequest(ctx, "POST", origin+"/oauth/mcp/register", jsonValue(Object{"client_name": "T3Lite · " + s.cfg.Label, "redirect_uris": []string{redirectURI}, "software_id": "t3code-peer-link"}), "application/json", "", &registered)
	if err != nil || status != 201 || registered.ClientID == "" {
		return "", time.Time{}, fail(status, err)
	}
	verifier := base64.RawURLEncoding.EncodeToString(randomBytes(32))
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	state := base64.RawURLEncoding.EncodeToString(randomBytes(16))
	var decided struct {
		Redirect string `json:"redirectTo"`
	}
	status, _, err = s.jsonRequest(ctx, "POST", origin+"/oauth/mcp/decision", jsonValue(Object{"authorization": Object{"response_type": "code", "client_id": registered.ClientID, "redirect_uri": redirectURI, "code_challenge": challenge, "code_challenge_method": "S256", "state": state, "resource": origin + "/mcp"}, "decision": Object{"_tag": "pairing-code", "access": in.Access, "code": in.PairingCode}}), "application/json", "", &decided)
	if err != nil || status != 200 {
		return "", time.Time{}, fail(status, err)
	}
	redirect, e := url.Parse(decided.Redirect)
	expected, _ := url.Parse(redirectURI)
	if e != nil || redirect.Scheme != expected.Scheme || redirect.Host != expected.Host || redirect.Path != expected.Path || redirect.User != nil || redirect.Fragment != "" {
		return "", time.Time{}, failure("incompatible", "The peer returned an invalid OAuth callback.")
	}
	query := redirect.Query()
	if query.Get("state") != state || query.Get("code") == "" {
		return "", time.Time{}, failure("pairing_rejected", "The peer did not approve the link. Check the pairing code and try again.")
	}
	if issuer := query.Get("iss"); issuer != "" && issuer != origin {
		return "", time.Time{}, failure("incompatible", "The peer returned an OAuth callback for another issuer.")
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {query.Get("code")}, "redirect_uri": {redirectURI}, "client_id": {registered.ClientID}, "code_verifier": {verifier}, "resource": {origin + "/mcp"}}
	var issued struct {
		Token     string  `json:"access_token"`
		Type      string  `json:"token_type"`
		ExpiresIn float64 `json:"expires_in"`
		Scope     string  `json:"scope"`
	}
	status, _, err = s.jsonRequest(ctx, "POST", origin+"/oauth/mcp/token", []byte(form.Encode()), "application/x-www-form-urlencoded", "", &issued)
	if err != nil || status != 200 {
		return "", time.Time{}, fail(status, err)
	}
	wanted, _ := scopes(in.Access)
	given := strings.Fields(issued.Scope)
	if issued.Token == "" || issued.Type != "Bearer" || issued.ExpiresIn <= 0 || issued.ExpiresIn > 366*24*60*60 || len(given) != len(wanted) {
		return "", time.Time{}, failure("incompatible", "The peer returned an invalid session or a different permission grant.")
	}
	for _, scope := range wanted {
		if !contains(given, scope) {
			return "", time.Time{}, failure("pairing_rejected", "The peer did not grant the requested link permissions.")
		}
	}
	return issued.Token, time.Now().UTC().Add(time.Duration(issued.ExpiresIn * float64(time.Second))), nil
}
func (s *Service) Link(ctx context.Context, in CreateInput) (Link, error) {
	if !s.enabled() {
		return Link{}, failure("disabled", linkedOff)
	}
	if _, err := scopes(in.Access); err != nil {
		return Link{}, err
	}
	if strings.TrimSpace(in.PairingCode) == "" || in.URL == "" {
		return Link{}, failure("pairing_rejected", "A peer address and pairing code are required.")
	}
	raw := append([]string{in.URL}, in.AlternateURLs...)
	origins := []string{}
	var peer descriptor
	var firstError error
	for _, entry := range raw {
		origin, err := peerOrigin(entry)
		if err != nil {
			if in.ExpectedEnvironmentID == "" {
				return Link{}, err
			}
			if firstError == nil {
				firstError = err
			}
			continue
		}
		if contains(origins, origin) {
			continue
		}
		if in.ExpectedEnvironmentID != "" {
			u, _ := url.Parse(origin)
			if s.cfg.IsOwnLoopback(u.Hostname()) {
				if firstError == nil {
					firstError = failure("unreachable", origin+" is this machine, not the selected environment.")
				}
				continue
			}
		}
		found, e := s.probe(ctx, origin)
		if e != nil {
			if in.ExpectedEnvironmentID == "" && len(origins) == 0 {
				return Link{}, e
			}
			if firstError == nil {
				firstError = e
			}
			continue
		}
		expected := in.ExpectedEnvironmentID
		if expected == "" && peer.EnvironmentID != "" {
			expected = peer.EnvironmentID
		}
		if expected != "" && found.EnvironmentID != expected {
			failure := failure("unreachable", origin+" answered as another environment.")
			failure.AnsweredAs = found.Label
			firstError = failure
			continue
		}
		if peer.EnvironmentID == "" {
			peer = found
		}
		origins = append(origins, origin)
	}
	if len(origins) == 0 {
		if firstError != nil {
			return Link{}, firstError
		}
		return Link{}, failure("unreachable", "The selected environment did not answer.")
	}
	if peer.EnvironmentID == s.cfg.EnvironmentID {
		return Link{}, failure("self", "That address is this environment.")
	}
	if !compatible(peer) {
		return Link{}, incompatible(peer.Label)
	}
	primary := origins[0]
	current, err := s.get(ctx, peer.EnvironmentID)
	if err == nil && current.ExpiresAt.After(time.Now()) && in.ExpectedEnvironmentID == "" && !contains(current.URLs, primary) {
		return Link{}, failure("pairing_rejected", "That environment is already linked at another address. If it moved, forget that link first.")
	}
	if err != nil {
		var pe *Error
		if !errors.As(err, &pe) || pe.Reason != "unknown_link" {
			return Link{}, err
		}
	}
	secure := strings.HasPrefix(primary, "https://")
	if secure {
		filtered := []string{}
		for _, origin := range origins {
			if strings.HasPrefix(origin, "https://") {
				filtered = append(filtered, origin)
			}
		}
		origins = filtered
	}
	token, expiry, err := s.linkSignIn(ctx, primary, in)
	if err != nil {
		return Link{}, err
	}
	secretName, err := s.writeSecret(token)
	if err != nil {
		return Link{}, storageError()
	}
	now := time.Now().UTC()
	linked := storedLink{Link: Link{EnvironmentID: peer.EnvironmentID, Label: peer.Label, URLs: origins, Access: in.Access, LinkedAt: now, ExpiresAt: expiry, LastReachedAt: &now}, SecretName: secretName, Fenced: true, Secure: secure}
	previous := ""
	_, err = s.db.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		row, e := tx.Get("peer-link", peer.EnvironmentID)
		if e == nil {
			previous = text(row["secretName"])
		} else if !errors.Is(e, store.ErrNotFound) {
			return nil, e
		}
		return nil, tx.Put("peer-link", peer.EnvironmentID, linked)
	})
	if err != nil {
		path, _ := s.secretPath(secretName)
		os.Remove(path)
		return Link{}, storageError()
	}
	if previous != "" {
		if p, e := s.secretPath(previous); e == nil {
			_ = os.Remove(p)
		}
	}
	s.endStreams(peer.EnvironmentID)
	return linked.Link, nil
}
func (s *Service) answering(ctx context.Context, link storedLink) (string, descriptor, error) {
	type answer struct {
		origin string
		peer   descriptor
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan answer, len(link.URLs))
	count := 0
	for _, raw := range link.URLs {
		origin, err := peerOrigin(raw)
		if err != nil || link.Secure && !strings.HasPrefix(origin, "https://") {
			continue
		}
		count++
		go func(origin string) {
			peer, err := s.probe(ctx, origin)
			if err == nil && peer.EnvironmentID == link.EnvironmentID {
				results <- answer{origin, peer}
			} else {
				results <- answer{}
			}
		}(origin)
	}
	for range count {
		select {
		case <-ctx.Done():
			return "", descriptor{}, failure("unreachable", link.Label+" did not answer.")
		case answer := <-results:
			if answer.origin != "" {
				return answer.origin, answer.peer, nil
			}
		}
	}
	return "", descriptor{}, failure("unreachable", link.Label+" did not answer at its linked addresses.")
}
func (s *Service) resolve(ctx context.Context, id string) (resolved, error) {
	var result resolved
	if !s.enabled() {
		return result, failure("disabled", linkedOff)
	}
	link, err := s.get(ctx, id)
	if err != nil {
		return result, err
	}
	if !link.ExpiresAt.After(time.Now()) {
		return result, failure("expired", "The link to "+link.Label+" expired. Link it again with a new pairing code.")
	}
	origin, peer, err := s.answering(ctx, link)
	if err != nil {
		return result, err
	}
	if !compatible(peer) {
		return result, incompatible(link.Label)
	}
	path, err := s.secretPath(link.SecretName)
	if err != nil {
		return result, err
	}
	token, err := os.ReadFile(path)
	if err != nil || len(token) == 0 {
		return result, failure("unknown_link", "The link lost its credential. Link it again.")
	}
	if latest, e := s.get(ctx, id); e != nil || latest.SecretName != link.SecretName {
		return result, failure("unknown_link", "This link changed while it was being opened.")
	}
	if peer.Label != link.Label {
		link.Label = peer.Label
		_ = s.update(ctx, id, func(v *storedLink) { v.Label = peer.Label })
	}
	return resolved{link: link, origin: origin, token: string(token), peer: peer}, nil
}
func (s *Service) List(ctx context.Context) ([]Object, error) {
	rows, err := s.all(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Object, len(rows))
	var wg sync.WaitGroup
	for i, link := range rows {
		wg.Add(1)
		go func(i int, link storedLink) {
			defer wg.Done()
			status := "expired"
			if link.ExpiresAt.After(time.Now()) {
				probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				_, peer, err := s.answering(probeCtx, link)
				status = "unreachable"
				if err == nil {
					status = "reachable"
					if peer.Label != link.Label {
						link.Label = peer.Label
						_ = s.update(ctx, link.EnvironmentID, func(v *storedLink) { v.Label = peer.Label })
					}
				}
			}
			v := Object{}
			_ = json.Unmarshal(jsonValue(link.Link), &v)
			v["status"] = status
			out[i] = v
		}(i, link)
	}
	wg.Wait()
	return out, nil
}
func (s *Service) Unlink(ctx context.Context, id string) (Object, error) {
	var removed storedLink
	exists := false
	_, err := s.db.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		row, e := tx.Get("peer-link", id)
		if errors.Is(e, store.ErrNotFound) {
			return nil, nil
		}
		if e != nil {
			return nil, e
		}
		if e = json.Unmarshal(jsonValue(row), &removed); e != nil {
			return nil, e
		}
		exists = true
		return nil, tx.Delete("peer-link", id)
	})
	if err != nil {
		return nil, storageError()
	}
	s.endStreams(id)
	ended := false
	if exists {
		if path, e := s.secretPath(removed.SecretName); e == nil {
			token, e := os.ReadFile(path)
			_ = os.Remove(path)
			if e == nil {
				if origin, _, e := s.answering(ctx, removed); e == nil {
					timeout, cancel := context.WithTimeout(ctx, s.timeout(origin))
					status, _, e := s.jsonRequest(timeout, "POST", origin+"/oauth/mcp/revoke", []byte(url.Values{"token": {string(token)}}.Encode()), "application/x-www-form-urlencoded", "", nil)
					cancel()
					ended = e == nil && status == 200
				}
			}
		}
	}
	return Object{"removed": exists, "endedThere": ended}, nil
}
