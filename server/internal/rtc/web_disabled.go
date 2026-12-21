//go:build !tailcatrtc

package rtc

import (
	"context"
	"net/http"
	"sync"

	"t3lite.local/server/internal/assets"
	"t3lite.local/server/internal/auth"
)

// RegisterWeb is inert without the local packet-path fork.
func RegisterWeb(context.Context, *http.ServeMux, string, *auth.Service, *assets.Service, string, *sync.RWMutex, RPCHandler) (*Service, error) {
	return nil, nil
}
