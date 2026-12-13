//go:build !windows

package game

// StartWatcher is for Windows. Elsewhere the user's service manager runs
// hobkeep game watch.
func StartWatcher() error { return nil }

// OnlyOne is for Windows. Elsewhere two watchers do no harm.
func OnlyOne() (bool, error) { return true, nil }
