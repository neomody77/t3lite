package rtc

import (
	"context"

	"t3lite.local/server/internal/auth"
)

const MaxRPCMessage = 32 << 20

// RPCHandler receives the authenticated bootstrap session and one direct generation.
// It calls Ready after admission and serializes all subsequent writes.
type RPCHandler func(context.Context, *auth.Session, RPCStream)

type RPCStream interface {
	Ready() error
	ReadMessage(context.Context) ([]byte, error)
	WriteMessage(context.Context, []byte) error
	CloseNow() error
}

// WebOwner restricts browser tunnels to full primary pairing sessions.
func WebOwner(a *auth.Service, session *auth.Session) bool {
	return session != nil && session.Method == "browser-session-cookie" && session.Subject == "one-time-token" && session.ProofKeyThumbprint == "" && !session.PeerLink &&
		a.CheckSession(session, readScope, "access:write", writeScope, "filesystem:write") == nil
}
