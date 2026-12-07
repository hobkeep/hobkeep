package system

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Account is one line of /etc/passwd.
type Account struct {
	Name  string
	UID   int
	GID   int
	Home  string
	Shell string
}

// GroupEntry is one line of /etc/group.
type GroupEntry struct {
	Name    string
	GID     int
	Members []string
}

// SubIDRange is one line of /etc/subuid or /etc/subgid.
type SubIDRange struct {
	Owner string
	Start int
	Count int
}

// etc reads the account databases under a filesystem root, so tests can
// use a fake one. Only local files are read: hobkeep creates local
// accounts, and NSS sources such as LDAP are not ours to inspect.
type etc struct {
	root string
	// getent, when set, looks one entry up through NSS (getent db key),
	// returning nil if there is none. Accounts may come from NSS rather
	// than /etc/passwd (systemd-userdb, extrausers); the files are still
	// what useradd and groupadd write.
	getent func(db, key string) ([]string, error)
}

// entry returns the fields of key in db (passwd or group), or nil.
func (e etc) entry(db, key string) ([]string, error) {
	if e.getent != nil {
		return e.getent(db, key)
	}
	rows, err := e.lines(db)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r[0] == key {
			return r, nil
		}
	}
	return nil, nil
}

func (e etc) lines(name string) ([][]string, error) {
	f, err := os.Open(filepath.Join(e.root, "etc", name)) // #nosec G304 -- fixed name under the configured root
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out [][]string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, strings.Split(line, ":"))
	}
	return out, sc.Err()
}

func (e etc) user(name string) (*Account, error) {
	r, err := e.entry("passwd", name)
	if err != nil {
		return nil, err
	}
	if r != nil {
		if len(r) != 7 || r[0] != name {
			return nil, fmt.Errorf("passwd: malformed entry for %s", name)
		}
		uid, err1 := strconv.Atoi(r[2])
		gid, err2 := strconv.Atoi(r[3])
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("/etc/passwd: bad ids for %s", name)
		}
		return &Account{Name: r[0], UID: uid, GID: gid, Home: r[5], Shell: r[6]}, nil
	}
	return nil, nil
}

func (e etc) group(name string) (*GroupEntry, error) {
	r, err := e.entry("group", name)
	if err != nil {
		return nil, err
	}
	if r != nil {
		if len(r) != 4 || r[0] != name {
			return nil, fmt.Errorf("group: malformed entry for %s", name)
		}
		gid, err := strconv.Atoi(r[2])
		if err != nil {
			return nil, fmt.Errorf("/etc/group: bad gid for %s", name)
		}
		var members []string
		if r[3] != "" {
			members = strings.Split(r[3], ",")
		}
		return &GroupEntry{Name: r[0], GID: gid, Members: members}, nil
	}
	return nil, nil
}

func (e etc) inGroup(user, group string) (bool, error) {
	g, err := e.group(group)
	if err != nil || g == nil {
		return false, err
	}
	return slices.Contains(g.Members, user), nil
}

func (e etc) subIDs(file string) ([]SubIDRange, error) {
	rows, err := e.lines(file)
	if err != nil {
		return nil, err
	}
	var out []SubIDRange
	for _, r := range rows {
		if len(r) != 3 {
			continue
		}
		start, err1 := strconv.Atoi(r[1])
		count, err2 := strconv.Atoi(r[2])
		if err1 != nil || err2 != nil || start < 0 || count <= 0 {
			return nil, fmt.Errorf("/etc/%s: bad range for %s", file, r[0])
		}
		out = append(out, SubIDRange{Owner: r[0], Start: start, Count: count})
	}
	return out, nil
}

// subIDCount is the size of the range given to the service user: the usual
// 65536, enough for any container image's uids.
const subIDCount = 65536

// freeSubIDs returns the start of a free range of subIDCount ids in both
// /etc/subuid and /etc/subgid, above every existing range and at least
// 100000, so it cannot overlap a range already given to someone.
func (e etc) freeSubIDs() (int, error) {
	start := 100000
	for _, f := range []string{"subuid", "subgid"} {
		rs, err := e.subIDs(f)
		if err != nil {
			return 0, err
		}
		for _, r := range rs {
			if end := r.Start + r.Count; end > start {
				start = end
			}
		}
	}
	// Keep ranges aligned, as useradd does.
	if rem := start % subIDCount; rem != 0 {
		start += subIDCount - rem
	}
	if start+subIDCount > 1<<31 {
		return 0, fmt.Errorf("no free subordinate id range")
	}
	return start, nil
}

// ownSubIDs returns the ranges owned by name in both files.
func (e etc) ownSubIDs(name string) (uid, gid []SubIDRange, err error) {
	for _, f := range []string{"subuid", "subgid"} {
		rs, err := e.subIDs(f)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range rs {
			if r.Owner != name {
				continue
			}
			if f == "subuid" {
				uid = append(uid, r)
			} else {
				gid = append(gid, r)
			}
		}
	}
	return uid, gid, nil
}
