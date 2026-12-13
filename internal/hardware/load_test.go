package hardware

import "testing"

func TestParseGPULoad(t *testing.T) {
	g, err := parseGPULoad([]byte("0, 42, 9000, 16380, 61, 140.50\n1, [N/A], 10, 100, [Not Supported], nan\n"))
	if err != nil || len(g) != 2 {
		t.Fatalf("%+v %v", g, err)
	}
	if *g[0].BusyPercent != 42 || *g[0].MemoryUsed != 9000<<20 || *g[0].Celsius != 61 || *g[0].Watts != 140.5 {
		t.Errorf("first: %+v", g[0])
	}
	if g[1].BusyPercent != nil || g[1].Celsius != nil || g[1].Watts != nil || *g[1].MemoryTotal != 100<<20 {
		t.Errorf("second: %+v", g[1])
	}
	for _, bad := range []string{"x, 1, 1, 1, 1, 1\n", "0, 1\n", "-1, 1, 1, 1, 1, 1\n"} {
		if _, err := parseGPULoad([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if g, err := parseGPULoad(nil); err != nil || len(g) != 0 {
		t.Errorf("empty: %v %v", g, err)
	}
}
