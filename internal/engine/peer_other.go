//go:build !linux && !darwin

package engine

import "net"

func peerUID(net.Conn) (int, error) { return -1, errNoPeerCred }
