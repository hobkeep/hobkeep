package hardware

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// Tool output formats drift between versions (lsblk prints ROTA as "1" in
// old releases and true in new ones; PowerShell prints enums as numbers or
// names). These types accept every form we have seen and never fail the
// whole document over one odd field.

type flexBool bool

func (b *flexBool) UnmarshalJSON(data []byte) error {
	switch strings.ToLower(strings.Trim(string(bytes.TrimSpace(data)), `"`)) {
	case "true", "1", "yes":
		*b = true
	default:
		*b = false
	}
	return nil
}

type flexUint uint64

func (u *flexUint) UnmarshalJSON(data []byte) error {
	s := strings.Trim(string(bytes.TrimSpace(data)), `"`)
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		*u = 0
		return nil //nolint:nilerr // unknown values are treated as absent
	}
	*u = flexUint(n)
	return nil
}

// flexString accepts a JSON string or number and keeps its text.
type flexString string

func (s *flexString) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	var str string
	if json.Unmarshal(data, &str) == nil {
		*s = flexString(str)
		return nil
	}
	if bytes.Equal(data, []byte("null")) {
		*s = ""
		return nil
	}
	*s = flexString(data)
	return nil
}

// flexList accepts either a JSON array or a single object (PowerShell's
// ConvertTo-Json unwraps one-element arrays in some versions).
type flexList[T any] []T

func (l *flexList[T]) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*l = nil
		return nil
	}
	if data[0] == '[' {
		var items []T
		if err := json.Unmarshal(data, &items); err != nil {
			return err
		}
		*l = items
		return nil
	}
	var one T
	if err := json.Unmarshal(data, &one); err != nil {
		return err
	}
	*l = []T{one}
	return nil
}
