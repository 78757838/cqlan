//go:build !linux && !darwin

package web

import "errors"

// statfsUsage is unavailable on this platform; the panel shows an em dash.
func statfsUsage(path string) (total, avail uint64, err error) {
	return 0, 0, errors.New("statfs unsupported on this platform")
}
