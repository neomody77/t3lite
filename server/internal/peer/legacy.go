package peer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"t3lite.local/server/internal/store"
)

// ImportLegacy reads metadata only; token bytes stay in their original .bin
// secret files. The marker prevents a locally unlinked legacy row reappearing.
func (s *Service) ImportLegacy(ctx context.Context) (int, error) {
	imported := false
	if err := s.db.View(ctx, func(tx *store.Tx) error {
		_, err := tx.Get("peer-import", "node-sqlite-v1")
		if err == nil {
			imported = true
			return nil
		}
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}); err != nil {
		return 0, storageError()
	}
	if imported {
		return 0, nil
	}
	path := filepath.Join(s.cfg.BaseDir, "userdata", "statev2.sqlite")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, storageError()
	}
	sourceURL := url.URL{Scheme: "file", Path: path}
	sourceURL.RawQuery = url.Values{"mode": {"ro"}, "_pragma": {"query_only(1)", "busy_timeout(5000)"}}.Encode()
	db, err := sql.Open("sqlite", sourceURL.String())
	if err != nil {
		return 0, storageError()
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var exists int
	if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='peer_environment_links'`).Scan(&exists); err != nil {
		return 0, storageError()
	}
	if exists == 0 {
		return 0, nil
	}
	columns, err := db.QueryContext(ctx, `PRAGMA table_info(peer_environment_links)`)
	if err != nil {
		return 0, storageError()
	}
	fenced := false
	for columns.Next() {
		var cid, notnull, pk int
		var name, kind string
		var defaultValue any
		if err = columns.Scan(&cid, &name, &kind, &notnull, &defaultValue, &pk); err != nil {
			columns.Close()
			return 0, storageError()
		}
		fenced = fenced || name == "fenced"
	}
	err = columns.Err()
	columns.Close()
	if err != nil {
		return 0, storageError()
	}
	fenceColumn := "0"
	if fenced {
		fenceColumn = "fenced"
	}
	rows, err := db.QueryContext(ctx, `SELECT environment_id,secret_name,label,urls_json,access,linked_at,expires_at,last_reached_at,last_error,`+fenceColumn+` FROM peer_environment_links`)
	if err != nil {
		return 0, storageError()
	}
	links := []storedLink{}
	for rows.Next() {
		var link storedLink
		var urls, linked, expiry string
		var reached, lastError sql.NullString
		var fence int
		if err = rows.Scan(&link.EnvironmentID, &link.SecretName, &link.Label, &urls, &link.Access, &linked, &expiry, &reached, &lastError, &fence); err != nil {
			rows.Close()
			return 0, storageError()
		}
		if link.EnvironmentID == "" || link.Label == "" {
			rows.Close()
			return 0, storageError()
		}
		if _, err = s.secretPath(link.SecretName); err != nil {
			rows.Close()
			return 0, err
		}
		if _, err = scopes(link.Access); err != nil {
			rows.Close()
			return 0, storageError()
		}
		if err = json.Unmarshal([]byte(urls), &link.URLs); err != nil {
			rows.Close()
			return 0, storageError()
		}
		if link.LinkedAt, err = time.Parse(time.RFC3339Nano, linked); err != nil {
			rows.Close()
			return 0, storageError()
		}
		if link.ExpiresAt, err = time.Parse(time.RFC3339Nano, expiry); err != nil {
			rows.Close()
			return 0, storageError()
		}
		if reached.Valid {
			v, e := time.Parse(time.RFC3339Nano, reached.String)
			if e != nil {
				rows.Close()
				return 0, storageError()
			}
			link.LastReachedAt = &v
		}
		if lastError.Valid {
			v := lastError.String
			link.LastError = &v
		}
		link.Fenced = fence == 1
		link.Secure = len(link.URLs) > 0 && strings.HasPrefix(link.URLs[0], "https://")
		links = append(links, link)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, storageError()
	}
	count := 0
	_, err = s.db.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		if _, err := tx.Get("peer-import", "node-sqlite-v1"); err == nil {
			return nil, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		for _, link := range links {
			if _, err := tx.Get("peer-link", link.EnvironmentID); err == nil {
				continue
			} else if !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			if err = tx.Put("peer-link", link.EnvironmentID, link); err != nil {
				return nil, err
			}
			count++
		}
		return nil, tx.Put("peer-import", "node-sqlite-v1", Object{"importedAt": time.Now().UTC().Format(time.RFC3339Nano), "count": count})
	})
	if err != nil {
		return 0, storageError()
	}
	return count, nil
}
