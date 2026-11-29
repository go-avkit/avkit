package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	x86With    = "processor\t: 0\nflags\t\t: fpu avx2 avx512f avx512bw\n"
	x86Without = "processor\t: 0\nflags\t\t: fpu avx2\n"
	arm        = "processor\t: 0\nFeatures\t: fp asimd\n"

	full = "mode: set\n" +
		"m/upscale/a.go:1.1,2.2 3 1\n" +
		"m/upscale/easu_perm_amd64.go:5.1,9.2 4 1\n"
	// The permute kernel never entered, a.go entered by the second binary only.
	noPerm = "mode: set\n" +
		"m/upscale/a.go:1.1,2.2 3 0\n" +
		"m/upscale/easu_perm_amd64.go:5.1,9.2 4 0\n" +
		"\n" +
		"m/upscale/a.go:1.1,2.2 3 7\n"
	hole = "mode: set\n" +
		"m/upscale/a.go:1.1,2.2 3 0\n" +
		"m/upscale/easu_perm_amd64.go:5.1,9.2 4 0\n"
)

func write(t *testing.T, s string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func gate(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := RootCmd()
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := cmd.Execute()
	return out.String(), err
}

func TestGate(t *testing.T) {
	need := "avx512f=upscale/easu_perm_amd64.go"
	for _, c := range []struct {
		name, profile, cpu string
		needs              []string
		ok                 bool
		want               string
	}{
		{"full, no excuse asked", full, "", nil, true, "7 of 7 statements ran"},
		{"full, AVX-512 present", full, x86With, []string{need}, true,
			"this CPU has avx512f: upscale/easu_perm_amd64.go is held like the rest"},
		{"kernel unmeasured, CPU lacks it", noPerm, x86Without, []string{need}, true,
			"::warning::4 statement(s) of upscale/easu_perm_amd64.go were NOT measured: this CPU has no avx512f"},
		{"kernel unmeasured on arm64", noPerm, arm, []string{need}, true, "::warning::4"},
		{"kernel unmeasured, CPU HAS it", noPerm, x86With, []string{need}, false, "easu_perm_amd64.go:5.1,9.2"},
		{"kernel unmeasured, no excuse asked", noPerm, "", nil, false, "4 statement(s) never ran"},
		{"another file unmeasured is never excused", hole, x86Without, []string{need}, false, "not covered: m/upscale/a.go:1.1,2.2"},
		{"an excuse that excuses nothing prints nothing", full, x86Without, []string{need}, true, "7 of 7"},
		{"empty profile is not a pass", "mode: set\n", "", nil, false, "nothing was measured"},
		{"no mode line", "m/a.go:1.1,2.2 3 1\n", "", nil, false, "no mode line"},
		{"no colon", "mode: set\nnonsense\n", "", nil, false, "line 2"},
		{"two fields", "mode: set\nm/a.go:1.1,2.2 3\n", "", nil, false, "line 2"},
		{"count not a number", "mode: set\nm/a.go:1.1,2.2 3 x\n", "", nil, false, "line 2"},
		{"negative statements", "mode: set\nm/a.go:1.1,2.2 -3 1\n", "", nil, false, "line 2"},
		{"cpuinfo without flags", full, "processor: 0\nnoflags\n", []string{need}, false, "no flags line"},
		{"malformed need", full, x86With, []string{"avx512f"}, false, "want FLAG=FILE"},
		{"need without file", full, x86With, []string{"avx512f="}, false, "want FLAG=FILE"},
	} {
		args := []string{"--cpuinfo", write(t, c.cpu)}
		for _, n := range c.needs {
			args = append(args, "--needs-cpu", n)
		}
		out, err := gate(t, append(args, write(t, c.profile))...)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok = %v\n%s", c.name, err, c.ok, out)
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("%s: output lacks %q:\n%s", c.name, c.want, out)
		}
		if c.ok && strings.Contains(out, "not covered") {
			t.Errorf("%s: a pass that lists an uncovered block:\n%s", c.name, out)
		}
	}
}

// A warning is the only trace of an excuse: a pass with no excuse has none.
func TestNoWarningWithoutExcuse(t *testing.T) {
	out, err := gate(t, "--cpuinfo", write(t, x86Without), "--needs-cpu", "avx512f=upscale/easu_perm_amd64.go", write(t, full))
	if err != nil || strings.Contains(out, "::warning::") {
		t.Fatalf("err %v, output:\n%s", err, out)
	}
}

func TestUnreadFiles(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	// A file that cannot be opened is said to be so, not parsed as an empty one.
	out, err := gate(t, missing)
	if err == nil || strings.Contains(out, "not a coverage profile") {
		t.Errorf("missing profile: err %v\n%s", err, out)
	}
	out, err = gate(t, "--cpuinfo", missing, "--needs-cpu", "avx512f=x.go", write(t, full))
	if err == nil || !strings.Contains(out, "CPU flags unread") || strings.Contains(out, "no flags line") {
		t.Errorf("unreadable cpuinfo: err %v\n%s", err, out)
	}
}

func TestMainExit(t *testing.T) {
	defer func(a []string, e func(int)) { os.Args, osExit = a, e }(os.Args, osExit)
	code := -1
	osExit = func(c int) { code = c }
	os.Args = []string{"covgate", write(t, full)}
	main()
	if code != -1 {
		t.Fatalf("a full profile exited %d", code)
	}
	os.Args = []string{"covgate", write(t, hole)}
	main()
	if code != 1 {
		t.Fatalf("a profile with a hole exited %d", code)
	}
}

func FuzzParseProfile(f *testing.F) {
	for _, s := range []string{full, noPerm, hole, "", "mode: set\n:\n", "mode: set\na: b 1 1\n", "mode: set\nm/a.go:1.1,2.2 99999999999999999999 1\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		blocks, err := parseProfile(strings.NewReader(s))
		if err != nil {
			return
		}
		for _, b := range blocks {
			if b.stmts < 0 || b.file == "" {
				t.Fatalf("accepted block %+v from %q", b, s)
			}
		}
	})
}
