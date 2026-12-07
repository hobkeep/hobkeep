//go:build windows

package engine

import "io/fs"

// checkOwner is a no-op on Windows for now: the socket lives under
// %LocalAppData%, whose inherited ACL already restricts access to the user.
// Explicit ACL verification is tracked for the Windows installer work.
func checkOwner(string, fs.FileInfo) error { return nil }

func checkGroup(string, fs.FileInfo, int) error { return nil }
