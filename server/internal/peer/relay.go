package peer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"t3lite.local/server/internal/auth"
)

type opened struct {
	response *http.Response
	cancel   context.CancelFunc
	peer     resolved
}

func (s *Service) openRemote(ctx context.Context, p Object, view string, params Object) (opened, error) {
	result := opened{}
	id, thread := text(p["environmentId"]), text(p["threadId"])
	if !s.enabled() {
		return result, readFailure("disabled", "", linkedOff)
	}
	if id == "" || thread == "" {
		return result, readFailure("thread_not_found", "", "The linked environment and thread are required.")
	}
	row, err := s.get(ctx, id)
	if err != nil {
		return result, readFailure("unknown_link", "", "This environment is no longer linked to the one this thread is on.")
	}
	peer, err := s.resolve(ctx, id)
	if err != nil {
		reason := "unreachable"
		var linkError *Error
		if errors.As(err, &linkError) && contains([]string{"unknown_link", "expired", "incompatible"}, linkError.Reason) {
			reason = linkError.Reason
		}
		return result, readFailure(reason, row.Label, err.Error())
	}
	if !peer.peer.Capabilities["linkThreadStream"] {
		return result, readFailure("incompatible", peer.link.Label, peer.link.Label+" does not share its threads over a link. Update it to read its threads from here.")
	}
	query := url.Values{"thread": {thread}}
	for key, value := range params {
		if text(value) == "" {
			return result, readFailure("unreachable", peer.link.Label, "The thread read request is incomplete.")
		}
		query.Set(key, text(value))
	}
	streamCtx, cancel := context.WithCancel(ctx)
	request, err := http.NewRequestWithContext(streamCtx, "GET", peer.origin+"/api/links/thread/"+view+"?"+query.Encode(), nil)
	if err != nil {
		cancel()
		return result, readFailure("unreachable", peer.link.Label, "The peer request could not be made.")
	}
	request.Header.Set("Authorization", "Bearer "+peer.token)
	if view == "stream" {
		request.Header.Set("Accept", "text/event-stream")
	} else {
		request.Header.Set("Accept", "application/json")
	}
	headerTimer := time.AfterFunc(s.timeout(peer.origin), cancel)
	response, err := s.client.Do(request)
	headerTimer.Stop()
	if err != nil {
		cancel()
		failure := readFailure("unreachable", peer.link.Label, peer.link.Label+" did not answer.")
		s.recordOutcome(ctx, id, failure)
		return result, failure
	}
	if response.StatusCode != 200 {
		defer response.Body.Close()
		defer cancel()
		bodyTimer := time.AfterFunc(s.timeout(peer.origin), cancel)
		defer bodyTimer.Stop()
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 65536))
		var refusal Object
		_ = json.Unmarshal(raw, &refusal)
		reason, message := "unreachable", peer.link.Label+" did not answer."
		switch response.StatusCode {
		case 404:
			reason = "incompatible"
			message = peer.link.Label + " does not share its threads over a link. Update it to read its threads from here."
			if refusal["error"] == "thread_not_found" {
				reason = "thread_not_found"
				message = "That thread is no longer on " + peer.link.Label + "."
			}
		case 401, 403:
			reason = "rejected"
			message = peer.link.Label + " refused the read. Its link may have been revoked there; link it again."
			if refusal["error"] == "linked_environments_off" {
				message = peer.link.Label + " has Linked environments turned off. Turn it on in its Settings → Labs."
			}
		}
		failure := readFailure(reason, peer.link.Label, message)
		if reason == "thread_not_found" {
			s.recordOutcome(ctx, id, nil)
		} else {
			s.recordOutcome(ctx, id, failure)
		}
		return result, failure
	}
	s.recordOutcome(ctx, id, nil)
	s.recordExpiry(ctx, id, response.Header.Get(expiryHeader))
	return opened{response: response, cancel: cancel, peer: peer}, nil
}
func (s *Service) remoteRead(ctx context.Context, p Object, view string, params Object) (Object, error) {
	opened, err := s.openRemote(ctx, p, view, params)
	if err != nil {
		return nil, err
	}
	defer opened.cancel()
	defer opened.response.Body.Close()
	timer := time.AfterFunc(s.timeout(opened.peer.origin), opened.cancel)
	defer timer.Stop()
	body, err := io.ReadAll(io.LimitReader(opened.response.Body, (16<<20)+1))
	if err != nil || len(body) > 16<<20 {
		return nil, readFailure("unreachable", opened.peer.link.Label, "The peer did not finish its answer.")
	}
	var value Object
	if json.Unmarshal(body, &value) != nil {
		return nil, readFailure("incompatible", opened.peer.link.Label, "The peer returned a thread answer this version cannot read.")
	}
	if view == "history" {
		if _, ok := value["items"].([]any); !ok {
			return nil, readFailure("incompatible", opened.peer.link.Label, "The peer returned an invalid history page.")
		}
		if _, ok := value["hasMoreHistory"].(bool); !ok {
			return nil, readFailure("incompatible", opened.peer.link.Label, "The peer returned an invalid history page.")
		}
		if number(value["snapshotSequence"]) < 0 {
			return nil, readFailure("incompatible", opened.peer.link.Label, "The peer returned an invalid history page.")
		}
	}
	if view == "item" {
		item, exists := value["item"]
		if !exists {
			return nil, readFailure("incompatible", opened.peer.link.Label, "The peer returned an invalid thread item.")
		}
		if item != nil {
			it, ok := item.(map[string]any)
			if !ok || text(it["id"]) == "" || it["id"] != p["itemId"] {
				return nil, readFailure("rejected", opened.peer.link.Label, "The peer returned a different thread item.")
			}
		}
	}
	return value, nil
}
func (s *Service) relay(ctx context.Context, p Object, send func(Object) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	id := text(p["environmentId"])
	release := s.track(id, cancel)
	defer release()
	opened, err := s.openRemote(ctx, p, "stream", nil)
	if err != nil {
		return err
	}
	defer opened.cancel()
	defer opened.response.Body.Close()
	if !strings.HasPrefix(strings.ToLower(opened.response.Header.Get("Content-Type")), "text/event-stream") {
		return readFailure("incompatible", opened.peer.link.Label, "The peer did not return a thread stream.")
	}
	if current, e := s.get(ctx, id); e != nil || current.SecretName != opened.peer.link.SecretName {
		return readFailure("unknown_link", opened.peer.link.Label, "The link changed while the thread was opening.")
	}
	// The cancellation owns only this request's response; a second subscription to
	// the same peer remains independent.
	settingsWake, stopSettings := s.settingsChanges()
	defer stopSettings()
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case _, ok := <-settingsWake:
				if !ok {
					settingsWake = nil
				}
			case <-tick.C:
			}
			if !s.enabled() {
				cancel()
				return
			}
		}
	}()
	silence := time.AfterFunc(s.cfg.SilentStreamTimeout, opened.cancel)
	defer silence.Stop()
	scanner := bufio.NewScanner(opened.response.Body)
	scanner.Buffer(make([]byte, 4096), 8<<20)
	data := []string{}
	dispatch := func() error {
		if len(data) == 0 {
			return nil
		}
		raw := strings.Join(data, "\n")
		data = nil
		var item Object
		if json.Unmarshal([]byte(raw), &item) != nil {
			return nil
		}
		switch text(item["kind"]) {
		case "snapshot":
			if text(obj(obj(item["projection"])["thread"])["id"]) != text(p["threadId"]) {
				return readFailure("rejected", opened.peer.link.Label, "The peer returned another thread's snapshot.")
			}
		case "event":
			event := obj(item["event"])
			if text(event["threadId"]) == "" {
				return nil
			}
			if text(event["threadId"]) != text(p["threadId"]) {
				return readFailure("rejected", opened.peer.link.Label, "The peer returned another thread's event.")
			}
			if text(event["type"]) == "" {
				return nil
			}
		case "synchronized":
		default:
			return nil
		}
		if !s.enabled() {
			return readFailure("disabled", opened.peer.link.Label, linkedOff)
		}
		if err := s.guard(ctx, "peerLinks.subscribeThread", p); err != nil {
			return err
		}
		return send(item)
	}
	for scanner.Scan() {
		silence.Reset(s.cfg.SilentStreamTimeout)
		line := scanner.Text()
		if line == "" {
			if err = dispatch(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(line, "data:")
			value = strings.TrimPrefix(value, " ")
			data = append(data, value)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	failure := readFailure("unreachable", opened.peer.link.Label, opened.peer.link.Label+" stopped streaming. Reconnect to read it again.")
	s.recordOutcome(ctx, id, failure)
	return failure
}
func (s *Service) settingsChanges() (<-chan struct{}, func()) {
	if s.cfg.SubscribeSettings != nil {
		return s.cfg.SubscribeSettings()
	}
	return nil, func() {}
}
func (s *Service) requestPairing(ctx context.Context, p Object, forLink bool) (Object, error) {
	if !s.enabled() {
		return nil, failure("disabled", linkedOff)
	}
	id := text(p["environmentId"])
	link, err := s.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !link.ExpiresAt.After(time.Now()) {
		return nil, failure("expired", "The link to "+link.Label+" expired. Link it again with a new pairing code.")
	}
	result := Object{"type": "unsupported", "environmentId": id, "label": link.Label, "urls": link.URLs}
	unsupported := func(reason string) (Object, error) { result["reason"] = reason; return result, nil }
	if link.Access != "full-access" {
		return unsupported("link_access")
	}
	peer, err := s.resolve(ctx, id)
	if err != nil {
		return unsupported("unreachable")
	}
	result["label"] = peer.link.Label
	if !peer.peer.Capabilities["linkClientPairing"] || forLink && !peer.peer.Capabilities["linkPairingForLink"] {
		return unsupported("version")
	}
	session := auth.CurrentSession(ctx)
	label := session.Client.Label
	if label == "" {
		label = strings.TrimSpace(strings.Join([]string{session.Client.Browser, session.Client.OS}, " on "))
	}
	if label == "" || label == "on" {
		label = "T3Lite client"
	}
	payload := Object{"scopes": session.Scopes, "clientLabel": label}
	if forLink {
		payload["scopes"] = []string{}
		payload["link"] = Object{"access": p["access"]}
	}
	var issued struct {
		Credential string    `json:"credential"`
		ExpiresAt  time.Time `json:"expiresAt"`
	}
	requestCtx, cancel := context.WithTimeout(ctx, s.timeout(peer.origin))
	defer cancel()
	status, headers, err := s.jsonRequest(requestCtx, "POST", peer.origin+"/api/peer-link/client-pairing", jsonValue(payload), "application/json", peer.token, &issued)
	if err != nil {
		return unsupported("unreachable")
	}
	if status == 404 {
		return unsupported("version")
	}
	if status != 200 || issued.Credential == "" || !issued.ExpiresAt.After(time.Now()) {
		return unsupported("refused")
	}
	s.recordExpiry(ctx, id, headers.Get(expiryHeader))
	delete(result, "reason")
	result["type"] = "credential"
	result["credential"] = issued.Credential
	result["expiresAt"] = issued.ExpiresAt
	return result, nil
}
