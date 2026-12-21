package host

import (
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"

	"github.com/tailscale/tailcat"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

type State struct {
	Version      int                  `json:"version"`
	Key          key.NodePrivate      `json:"key"`
	PresharedKey tailcat.PresharedKey `json:"presharedKey"`
	Region       *tailcfg.DERPRegion  `json:"region"`
}

func ValidateTarget(target string) error {
	ap, err := netip.ParseAddrPort(target)
	if err != nil || !ap.Addr().Unmap().IsLoopback() || ap.Port() == 0 {
		return errors.New("target must be a numeric loopback address and nonzero port")
	}
	return nil
}

// A complete region avoids fetching a DERP map or contacting a coordination service.
func DefaultRegion() *tailcfg.DERPRegion {
	return &tailcfg.DERPRegion{RegionID: 1, RegionCode: "nyc", RegionName: "New York City", Nodes: []*tailcfg.DERPNode{{Name: "1", RegionID: 1, HostName: "derp1-all.tailscale.com"}}}
}

func LoadState(dir string) (*State, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("state directory must be absolute")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("invalid state directory")
	}
	if err = privatePermissions(dir, true); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "identity.json")
	read := func() (*State, error) {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("invalid identity file")
		}
		if err = privatePermissions(path, false); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var state State
		if json.Unmarshal(data, &state) != nil || state.Version != 1 || state.Key.IsZero() || state.PresharedKey.IsZero() || state.Region == nil || state.Region.RegionID == 0 || len(state.Region.Nodes) == 0 {
			return nil, errors.New("invalid persistent tailcat identity")
		}
		return &state, nil
	}
	if state, err := read(); err == nil {
		return state, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	state := &State{Version: 1, Key: key.NewNode(), PresharedKey: tailcat.NewPresharedKey(), Region: DefaultRegion()}
	data, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, ".identity-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err = tmp.Chmod(0600); err != nil {
		return nil, err
	}
	if _, err = tmp.Write(data); err != nil {
		return nil, err
	}
	if err = tmp.Sync(); err != nil {
		return nil, err
	}
	if err = tmp.Close(); err != nil {
		return nil, err
	}
	// Publish without replacement: racing first starts must both use the same winner.
	if err = os.Link(tmp.Name(), path); err != nil && !os.IsExist(err) {
		return nil, err
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return read()
}
