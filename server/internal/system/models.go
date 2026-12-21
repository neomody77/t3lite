package system

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

func generatorError(detail string) error { return tagged("TextGeneratorError", "detail", detail) }
func (s *Service) listModels(ctx context.Context, payload Object) (Object, error) {
	id := text(payload["id"])
	saved := obj(obj(s.config.Settings.Get()["textGenerators"])[id])
	c := saved
	if supplied, ok := payload["config"]; ok {
		c = copyObject(obj(supplied))
		if c == nil {
			return nil, generatorError("Text generator configuration is required.")
		}
		if c["apiKey"] == "••••••" {
			c["apiKey"] = ""
			if saved["baseUrl"] == c["baseUrl"] {
				c["apiKey"] = saved["apiKey"]
			}
		}
	}
	if c == nil {
		return nil, generatorError("That text generator no longer exists.")
	}
	kind := text(c["kind"])
	if kind != "anthropic" && kind != "openaiCompatible" {
		return nil, generatorError("Unsupported text generator kind.")
	}
	base, e := url.Parse(text(c["baseUrl"]))
	if e != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, generatorError("Text generator base URL must be an HTTP(S) URL without credentials, query, or fragment.")
	}
	key := ""
	if value, ok := c["apiKey"]; ok {
		var valid bool
		key, valid = value.(string)
		if !valid {
			return nil, generatorError("The text generator secret reference could not be resolved. Configure a literal key or resolve the secret source first.")
		}
	}
	label := strings.TrimSpace(text(c["label"]))
	if label == "" {
		label = base.Host
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return errors.New("text generator redirects are not followed")
	}}
	send := func(method, path string, body Object) (Object, error) {
		var reader io.Reader
		if body != nil {
			b, e := json.Marshal(body)
			if e != nil {
				return nil, e
			}
			reader = bytes.NewReader(b)
		}
		req, e := http.NewRequestWithContext(ctx, method, strings.TrimRight(base.String(), "/")+path, reader)
		if e != nil {
			return nil, generatorError("Invalid text generator request.")
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if kind == "anthropic" {
			req.Header.Set("x-api-key", key)
			req.Header.Set("anthropic-version", "2023-06-01")
		} else if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		response, e := client.Do(req)
		if e != nil {
			return nil, generatorError(label + " could not be reached.")
		}
		defer response.Body.Close()
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return nil, generatorError(fmt.Sprintf("%s returned HTTP %d.", label, response.StatusCode))
		}
		b, e := io.ReadAll(io.LimitReader(response.Body, 8*1024*1024+1))
		if e != nil || len(b) > 8*1024*1024 {
			return nil, generatorError(label + " returned an unreadable or oversized response.")
		}
		var value Object
		if json.Unmarshal(b, &value) != nil || value == nil {
			return nil, generatorError(label + " returned invalid JSON.")
		}
		return value, nil
	}
	models := []Object{}
	byID := map[string]Object{}
	after := ""
	for page := 0; page < 10; page++ {
		path := "/models"
		if kind == "anthropic" {
			query := url.Values{"limit": []string{"1000"}}
			if after != "" {
				query.Set("after_id", after)
			}
			path += "?" + query.Encode()
		}
		list, e := send(http.MethodGet, path, nil)
		if e != nil {
			return nil, e
		}
		data, ok := list["data"].([]any)
		if !ok {
			return nil, generatorError(label + " returned an invalid model list.")
		}
		for _, entry := range data {
			m := obj(entry)
			rawID, ok := m["id"].(string)
			if !ok {
				return nil, generatorError(label + " returned an invalid model identifier.")
			}
			modelID := strings.TrimSpace(rawID)
			if modelID == "" {
				continue
			}
			nameField := "name"
			if kind == "anthropic" {
				nameField = "display_name"
			}
			name := strings.TrimSpace(text(m[nameField]))
			if name == "" {
				name = modelID
			}
			model := Object{"id": modelID, "name": name}
			if kind == "anthropic" {
				byID[modelID] = model
			} else {
				models = append(models, model)
			}
		}
		if kind != "anthropic" || list["has_more"] != true || text(list["last_id"]) == "" || list["last_id"] == after {
			break
		}
		after = text(list["last_id"])
	}
	if kind == "anthropic" {
		for _, m := range byID {
			models = append(models, m)
		}
	}
	sort.Slice(models, func(i, j int) bool { return text(models[i]["id"]) < text(models[j]["id"]) })
	result := Object{"models": models}
	if payload["test"] != true {
		return result, nil
	}
	model := text(payload["model"])
	if model == "" {
		for _, m := range models {
			v := text(m["id"])
			l := strings.ToLower(v)
			if strings.Contains(l, "haiku") || strings.Contains(l, "mini") || strings.Contains(l, "flash") || strings.Contains(l, "nano") {
				model = v
				break
			}
		}
		if model == "" && len(models) > 0 {
			model = text(models[0]["id"])
		}
	}
	if model == "" {
		return nil, generatorError(label + " lists no models to test with.")
	}
	path := "/chat/completions"
	body := Object{"model": model, "messages": []Object{{"role": "user", "content": "Reply with OK."}}}
	if kind == "anthropic" {
		path = "/messages"
		body["max_tokens"] = 8192
	}
	response, e := send(http.MethodPost, path, body)
	if e != nil {
		return nil, e
	}
	answer := ""
	if kind == "anthropic" {
		if response["stop_reason"] == "max_tokens" {
			return nil, generatorError(label + " reached its output limit.")
		}
		if blocks, ok := response["content"].([]any); ok {
			for _, block := range blocks {
				m := obj(block)
				if m["type"] == "text" {
					answer += text(m["text"])
				}
			}
		}
	} else {
		if choices, ok := response["choices"].([]any); ok && len(choices) > 0 {
			choice := obj(choices[0])
			if choice["finish_reason"] == "length" {
				return nil, generatorError(label + " reached its output limit.")
			}
			answer = text(obj(choice["message"])["content"])
		}
	}
	if strings.TrimSpace(answer) == "" {
		return nil, generatorError(label + " returned no text.")
	}
	result["testedModel"] = model
	return result, nil
}
