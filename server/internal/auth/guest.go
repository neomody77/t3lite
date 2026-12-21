package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
)

// GuestBackend keeps projection ownership outside auth. Every lookup must return
// the current share, and PublicHost must come from administrator configuration or
// the active connector, never the incoming Host header.
type GuestBackend interface {
	LookupGuestShare(context.Context, string) (*GuestShare, error)
	RedeemGuestShare(ctx context.Context, threadID, shareID, name string) error
	GuestPublicHost(context.Context) (string, error)
	GuestSharingEnabled(context.Context) bool
}
type GuestShare struct {
	ThreadID  string
	ID        string
	Host      string
	ExpiresAt time.Time
	GuestName string
	Archived  bool
	Deleted   bool
}
type GuestSession struct {
	Kind      string `json:"kind"`
	ThreadID  string `json:"threadId"`
	ShareID   string `json:"shareId"`
	GuestName string `json:"guestName,omitempty"`
}
type GuestError struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

func (e *GuestError) Error() string { return e.Message }
func guestError(reason string) *GuestError {
	message := map[string]string{"invalid": "This guest link is not valid.", "inactive": "This guest link is no longer active.", "stale_page": "This page is for an older guest link. Reload it to continue.", "rejected": "The owner's server rejected this request."}[reason]
	return &GuestError{Reason: reason, Message: message}
}
func (s *Service) guestKey() ([]byte, error) {
	return loadOrCreateKey(filepath.Join(s.secretsDir, "guest-share-signing-key.bin"))
}
func guestMAC(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(value))
	return mac.Sum(nil)
}
func (s *Service) activeGuestShare(ctx context.Context, id, threadID string, session bool) (*GuestShare, error) {
	backend := s.cfg.Guest
	if backend == nil || !backend.GuestSharingEnabled(ctx) {
		return nil, guestError("inactive")
	}
	share, err := backend.LookupGuestShare(ctx, id)
	if err != nil || share == nil {
		return nil, guestError("inactive")
	}
	host, err := backend.GuestPublicHost(ctx)
	if err != nil || host == "" || share.ID != id || threadID != "" && threadID != share.ThreadID || share.Host != host || share.Archived || share.Deleted || !share.ExpiresAt.After(time.Now()) || session && share.GuestName == "" {
		return nil, guestError("inactive")
	}
	return share, nil
}

// CreateGuestInvite signs an already-created share. It does not create a share or
// grant environment access; the projection remains the revocation authority.
func (s *Service) CreateGuestInvite(ctx context.Context, shareID string) (string, error) {
	if _, err := s.activeGuestShare(ctx, shareID, "", false); err != nil {
		return "", err
	}
	key, err := s.guestKey()
	if err != nil {
		return "", err
	}
	return shareID + "." + base64.RawURLEncoding.EncodeToString(guestMAC(key, "guest-invite:"+shareID)[:16]), nil
}
func validGuestName(name string) bool {
	if name == "" || strings.TrimSpace(name) != name {
		return false
	}
	length := 0
	for _, r := range name {
		length += utf16.RuneLen(r)
		if unicode.IsControl(r) || r == 0x2028 || r == 0x2029 || r == 0x061c || r == 0x200e || r == 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return false
		}
	}
	return length <= 40
}
func (s *Service) RedeemGuest(ctx context.Context, credential, name string) (string, string, error) {
	if !validGuestName(name) {
		return "", "", guestError("invalid")
	}
	parts := strings.Split(credential, ".")
	if len(parts) != 2 || parts[0] == "" || len(credential) > 16384 {
		return "", "", guestError("invalid")
	}
	key, err := s.guestKey()
	if err != nil {
		return "", "", err
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !hmac.Equal(signature, guestMAC(key, "guest-invite:"+parts[0])[:16]) {
		return "", "", guestError("invalid")
	}
	share, err := s.activeGuestShare(ctx, parts[0], "", false)
	if err != nil {
		return "", "", err
	}
	if err = s.cfg.Guest.RedeemGuestShare(ctx, share.ThreadID, share.ID, name); err != nil {
		return "", "", guestError("rejected")
	}
	payload := base64.RawURLEncoding.EncodeToString([]byte(jsonString(GuestSession{Kind: "session", ThreadID: share.ThreadID, ShareID: share.ID, GuestName: name})))
	return payload + "." + base64.RawURLEncoding.EncodeToString(guestMAC(key, payload)), share.ID, nil
}
func (s *Service) VerifyGuestSession(ctx context.Context, token string) (*GuestSession, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 || len(token) > 16384 {
		return nil, guestError("invalid")
	}
	key, err := s.guestKey()
	if err != nil {
		return nil, err
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !hmac.Equal(signature, guestMAC(key, parts[0])) {
		return nil, guestError("invalid")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, guestError("invalid")
	}
	var c GuestSession
	if json.Unmarshal(payload, &c) != nil || c.Kind != "session" || c.ShareID == "" || c.ThreadID == "" || c.GuestName != "" && !validGuestName(c.GuestName) {
		return nil, guestError("invalid")
	}
	share, err := s.activeGuestShare(ctx, c.ShareID, c.ThreadID, true)
	if err != nil {
		return nil, err
	}
	if c.GuestName == "" {
		c.GuestName = share.GuestName
	}
	return &c, nil
}
func (s *Service) AuthenticateGuest(r *http.Request) (*GuestSession, error) {
	shareID := r.URL.Query().Get("share")
	if shareID == "" {
		return nil, guestError("invalid")
	}
	cookie, err := r.Cookie("t3_guest_" + shareID)
	if err != nil {
		return nil, guestError("invalid")
	}
	session, err := s.VerifyGuestSession(r.Context(), cookie.Value)
	if err != nil {
		return nil, err
	}
	if session.ShareID != shareID {
		return nil, guestError("stale_page")
	}
	return session, nil
}
func WriteGuestError(w http.ResponseWriter, err error) {
	var guest *GuestError
	if errors.As(err, &guest) {
		writeJSON(w, 403, guest)
		return
	}
	WriteError(w, err)
}
func (s *Service) handleGuestRedeem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Credential string `json:"credential"`
		Name       string `json:"name"`
	}
	if err := readJSON(w, r, &in); err != nil {
		writeJSON(w, 400, map[string]string{"reason": "invalid", "message": "The request was not valid."})
		return
	}
	if !validGuestName(in.Name) || strings.TrimSpace(in.Credential) == "" || in.Credential != strings.TrimSpace(in.Credential) {
		writeJSON(w, 400, map[string]string{"reason": "invalid", "message": "The request was not valid."})
		return
	}
	token, id, err := s.RedeemGuest(r.Context(), in.Credential, in.Name)
	if err != nil {
		WriteGuestError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "t3_guest_" + id, Value: token, Path: "/api/guest", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: 86400})
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
func (s *Service) handleGuestSession(w http.ResponseWriter, r *http.Request) {
	if _, err := s.AuthenticateGuest(r); err != nil {
		WriteGuestError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
