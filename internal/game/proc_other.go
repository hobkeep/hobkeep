//go:build !linux && !windows && !darwin

package game

import "errors"

// Processes is not supported on this system yet.
func Processes() ([]string, error) {
	return nil, errors.New("watching for games works on Linux and Windows")
}
