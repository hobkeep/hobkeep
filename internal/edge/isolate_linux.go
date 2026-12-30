//go:build linux

package edge

import (
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Isolate deletes the default routes of the network namespace it runs in,
// then checks the namespace with the same rule the edge applies before every
// request. It runs in a short-lived helper that joins hobkeep-edge's
// namespace with NET_ADMIN; the edge itself has no capabilities, so it can
// neither do this nor undo it.
func Isolate() error {
	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		for range 16 { // there may be more than one; ESRCH or ENOENT: none left
			err := delDefault(family)
			if errors.Is(err, unix.ESRCH) || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EAFNOSUPPORT) {
				break
			}
			if err != nil {
				return fmt.Errorf("deleting the default route (family %d): %w", family, err)
			}
		}
	}
	return checkOffline("/proc/net")
}

// delDefault sends one RTM_DELROUTE for the main table's default route.
func delDefault(family uint8) error {
	s, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer unix.Close(s)
	if err := unix.Bind(s, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	type request struct {
		h unix.NlMsghdr
		r unix.RtMsg
	}
	req := request{
		h: unix.NlMsghdr{Type: unix.RTM_DELROUTE, Flags: unix.NLM_F_REQUEST | unix.NLM_F_ACK, Seq: 1},
		r: unix.RtMsg{Family: family, Table: unix.RT_TABLE_MAIN, Scope: unix.RT_SCOPE_NOWHERE},
	}
	req.h.Len = uint32(unsafe.Sizeof(req))
	b := (*[unsafe.Sizeof(req)]byte)(unsafe.Pointer(&req))[:] // #nosec G103 -- a fixed-size netlink message
	if err := unix.Sendto(s, b, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 4096)
	n, _, err := unix.Recvfrom(s, buf, 0)
	if err != nil {
		return err
	}
	msgs, err := syscall.ParseNetlinkMessage(buf[:n])
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if m.Header.Type == unix.NLMSG_ERROR && len(m.Data) >= 4 {
			// nlmsgerr starts with the negated errno, or 0 for success.
			code := int64(int32(binary.NativeEndian.Uint32(m.Data[:4]))) // #nosec G115 -- reinterpreting the kernel's int32
			if code == 0 {
				return nil
			}
			if code < 0 && code > -4096 {
				return syscall.Errno(uint32(-code))
			}
			return fmt.Errorf("netlink error %d", code)
		}
	}
	return errors.New("no answer from netlink")
}
