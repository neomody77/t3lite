package tailcat

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

func TestPairingLinkPreservesNativeContract(t *testing.T) {
	address := "tcAbC_+=/.-"
	code := "one+time/code&equals=question?"
	link, err := BuildPairingLink(address, DefaultServicePort, "env-1", code)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "t3lite" || u.Host != "tailcat" || u.Path != "" || u.Fragment != "" {
		t.Fatal("link is incompatible with the existing native pairing route")
	}
	query := u.Query()
	want := map[string]string{"v": "1", "address": address, "port": "3773", "environmentId": "env-1", "pairingCode": code}
	if len(query) != len(want) {
		t.Fatal("link introduced unexpected protocol fields")
	}
	for key, value := range want {
		if len(query[key]) != 1 || query.Get(key) != value {
			t.Errorf("query field %s did not round-trip", key)
		}
	}
}

func TestPairingLinkRejectsInvalidInputWithoutEchoingSecrets(t *testing.T) {
	for _, input := range []struct {
		address string
		port    int
		env     string
		code    string
	}{
		{"tcPrivate?bad", 3773, "env-1", "private-code"},
		{"tcPrivate", 0, "env-1", "private-code"},
		{"tcPrivate", 65536, "env-1", "private-code"},
		{"tcPrivate", 3773, "", "private-code"},
		{"tcPrivate", 3773, "env-1", ""},
		{"tcPrivate", 3773, "env-1", "private code"},
		{"tcPrivate", 3773, "env-1", "private\x00code"},
		{"tc" + strings.Repeat("A", 16384), 3773, "env-1", "private-code"},
	} {
		link, err := BuildPairingLink(input.address, input.port, input.env, input.code)
		if err == nil || link != "" {
			t.Fatal("accepted invalid link input")
		}
		if strings.Contains(err.Error(), "Private") || strings.Contains(err.Error(), "private") {
			t.Fatal("pairing validation echoed a secret")
		}
	}
}

func TestStartRejectsRelativeInstallationDirectory(t *testing.T) {
	if _, err := Start(context.Background(), Config{BaseDir: "relative"}); err == nil {
		t.Fatal("accepted a relative state location")
	}
}
