package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestParseQuality(t *testing.T) {
	s := "[Parsed_psnr_0] PSNR r:30.0 g:31.5 b:inf average:40 min:1 max:2\n" +
		"[Parsed_ssim_1] SSIM R:0.98 (17.0) G:0.97 (15.0) B:0.96 (14.0) All:0.970000 (15.2)\n"
	p, k, err := parseQuality(s)
	if err != nil {
		t.Fatal(err)
	}
	if want := (30.0 + 31.5 + 100) / 3; p < want-1e-9 || p > want+1e-9 {
		t.Errorf("psnr %v want %v", p, want)
	}
	if k != 0.97 {
		t.Errorf("ssim %v", k)
	}
	if _, _, err := parseQuality("nothing"); err == nil {
		t.Error("garbage accepted")
	}
}

func TestParseUtime(t *testing.T) {
	v, err := parseUtime("frame= 3\nbench: utime=1.250s\nbench: maxrss=1")
	if err != nil || v != 1.25 {
		t.Fatalf("%v %v", v, err)
	}
	if _, err := parseUtime("x"); err == nil {
		t.Error("garbage accepted")
	}
}

func TestRunUsage(t *testing.T) {
	var o, e bytes.Buffer
	if run(nil, &o, &e) != 2 || !strings.Contains(e.String(), "usage") {
		t.Error("no usage")
	}
	if run([]string{"bogus"}, &o, &e) != 1 {
		t.Error("bogus accepted")
	}
	if run([]string{"quality"}, &o, &e) != 1 {
		t.Error("missing flags accepted")
	}
	if run([]string{"quality", "-gt", "x", "-dir", "y", "-factor", "9"}, &o, &e) != 1 {
		t.Error("factor 9 accepted")
	}
}
