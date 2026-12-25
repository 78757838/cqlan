//go:build !windows

package wintun

import "errors"

var ErrUnsupported = errors.New("wintun is only supported on windows")

type Adapter struct{}

type Session struct{}

func Load(path string) error                 { return ErrUnsupported }
func CreateAdapter(name, tunnelType string, guid *GUID) (*Adapter, error) {
	return nil, ErrUnsupported
}
