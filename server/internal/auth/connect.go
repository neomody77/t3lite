package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

type ConnectDeviceRequest struct {
	VerificationCode string  `json:"verificationCode"`
	Client           *Client `json:"client,omitempty"`
}
type ConnectDevice struct {
	ProofKeyThumbprint string    `json:"proofKeyThumbprint"`
	VerificationCode   string    `json:"verificationCode"`
	Client             *Client   `json:"client,omitempty"`
	ApprovedAt         time.Time `json:"approvedAt"`
}

func verificationCode(jkt string) string {
	const source = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	const target = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	out := make([]byte, 0, 9)
	for i, r := range jkt {
		if i >= 8 {
			break
		}
		if i == 4 {
			out = append(out, '-')
		}
		n := strings.IndexRune(source, r)
		if n < 0 {
			n = 0
		}
		out = append(out, target[n%len(target)])
	}
	return string(out)
}
func (s *Service) ApproveConnectDevice(pairingID string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var jkt string
	var client sql.NullString
	err = tx.QueryRow(`SELECT proof_key_thumbprint,requested_client_json FROM auth_pairing_links WHERE id=? AND requires_connect_approval=1 AND proof_key_thumbprint IS NOT NULL AND revoked_at IS NULL AND consumed_at IS NULL AND expires_at>?`, pairingID, timestamp(time.Now())).Scan(&jkt, &client)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if jkt == "" {
		return false, nil
	}
	_, err = tx.Exec(`INSERT INTO auth_connect_devices(proof_key_thumbprint,client_json,approved_at) VALUES(?,?,?) ON CONFLICT(proof_key_thumbprint) DO UPDATE SET client_json=COALESCE(auth_connect_devices.client_json,excluded.client_json)`, jkt, client, timestamp(time.Now()))
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	s.notifyChanges()
	return true, nil
}
func (s *Service) RevokeConnectDevice(jkt string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now := timestamp(time.Now())
	trust, err := tx.Exec(`DELETE FROM auth_connect_devices WHERE proof_key_thumbprint=?`, jkt)
	if err != nil {
		return false, err
	}
	if _, err = tx.Exec(`UPDATE auth_pairing_links SET revoked_at=? WHERE proof_key_thumbprint=? AND consumed_at IS NULL AND revoked_at IS NULL`, now, jkt); err != nil {
		return false, err
	}
	rows, err := tx.Query(`UPDATE auth_sessions SET revoked_at=? WHERE proof_key_thumbprint=? AND revoked_at IS NULL RETURNING session_id`, now, jkt)
	if err != nil {
		return false, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return false, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	a, err := trust.RowsAffected()
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	s.closeConnections(ids)
	s.notifyChanges()
	return a+int64(len(ids)) > 0, nil
}
func (s *Service) ListConnectDevices() ([]ConnectDevice, error) {
	rows, err := s.db.Query(`SELECT proof_key_thumbprint,client_json,approved_at FROM auth_connect_devices ORDER BY approved_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConnectDevice{}
	for rows.Next() {
		var v ConnectDevice
		var client sql.NullString
		var date string
		if err = rows.Scan(&v.ProofKeyThumbprint, &client, &date); err != nil {
			return nil, err
		}
		v.VerificationCode = verificationCode(v.ProofKeyThumbprint)
		if client.Valid {
			if err = json.Unmarshal([]byte(client.String), &v.Client); err != nil {
				return nil, err
			}
		}
		if v.ApprovedAt, err = time.Parse(time.RFC3339Nano, date); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Service) handleApproveConnectDevice(w http.ResponseWriter, r *http.Request) {
	if err := RequireScopes(CurrentSession(r.Context()), "access:write"); err != nil {
		WriteError(w, err)
		return
	}
	var in struct {
		PairingLinkID string `json:"pairingLinkId"`
	}
	if err := readJSON(w, r, &in); err != nil {
		WriteError(w, err)
		return
	}
	if strings.TrimSpace(in.PairingLinkID) == "" {
		WriteError(w, invalidRequest("invalid_command"))
		return
	}
	approved, err := s.ApproveConnectDevice(in.PairingLinkID)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"approved": approved})
}
func (s *Service) handleRevokeConnectDevice(w http.ResponseWriter, r *http.Request) {
	if err := RequireScopes(CurrentSession(r.Context()), "access:write"); err != nil {
		WriteError(w, err)
		return
	}
	var in struct {
		ProofKeyThumbprint string `json:"proofKeyThumbprint"`
	}
	if err := readJSON(w, r, &in); err != nil {
		WriteError(w, err)
		return
	}
	if strings.TrimSpace(in.ProofKeyThumbprint) == "" {
		WriteError(w, invalidRequest("invalid_command"))
		return
	}
	revoked, err := s.RevokeConnectDevice(in.ProofKeyThumbprint)
	if err != nil {
		WriteError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"revoked": revoked})
}
