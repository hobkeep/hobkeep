package hardware

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// Capturing a machine and replaying the capture must give the same report.
func TestCaptureRoundTrip(t *testing.T) {
	for _, name := range []string{"wsl2-ryzen9600x-rtx5060ti", "macbook-air-m4", "windows11-ryzen9600x-rtx5060ti", "linux-ryzen7-rx7900xt"} {
		t.Run(name, func(t *testing.T) {
			src, err := FixtureSources(filepath.Join("testdata", "machines", name))
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if _, err := Capture(context.Background(), src, dir); err != nil {
				t.Fatal(err)
			}
			replay, err := FixtureSources(dir)
			if err != nil {
				t.Fatal(err)
			}
			want := Detect(context.Background(), src)
			got := Detect(context.Background(), replay)
			if !reflect.DeepEqual(want, got) {
				a, _ := json.Marshal(want)
				b, _ := json.Marshal(got)
				t.Fatalf("replay differs:\nwant %s\ngot  %s", a, b)
			}
		})
	}
}

func TestCaptureFilesArePrivate(t *testing.T) {
	src, err := FixtureSources(filepath.Join("testdata", "machines", "macbook-air-m4"))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "cap")
	files, err := Capture(context.Background(), src, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("nothing captured")
	}
	if runtime.GOOS == "windows" {
		return
	}
	for _, f := range append(files, ".") {
		fi, err := os.Stat(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v; captures must be private", f, fi.Mode().Perm())
		}
	}
}

func TestScrubber(t *testing.T) {
	s := scrubber{replacer: strings.NewReplacer("muz", "user", "muz-pc", "host")}
	in := []byte(`{"SPDisplaysDataType":[{"_name":"Apple M4","spdisplays_ndrvs":[{"_spdisplays_display-serial-number":"a1b2c3d4"}],` +
		`"volume_uuid":"0A1B2C3D-0000-4000-8000-000000000001","path":"/Users/muz/x"}]}`)
	out := string(s.probe(Probe{ID: ProbeSPDisplays}, in))
	for _, leak := range []string{"a1b2c3d4", "0A1B2C3D", "muz", "spdisplays_ndrvs"} {
		if strings.Contains(out, leak) {
			t.Errorf("scrubbed output still contains %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "Apple M4") {
		t.Errorf("hardware model was removed:\n%s", out)
	}
	txt := string(s.text([]byte("Serial\t\t: 10000000abcdef\nmodel name\t: X\nid 123e4567-e89b-12d3-a456-426614174000\n")))
	if strings.Contains(txt, "abcdef") || strings.Contains(txt, "123e4567") || !strings.Contains(txt, "model name\t: X") {
		t.Errorf("text scrub:\n%s", txt)
	}
}
