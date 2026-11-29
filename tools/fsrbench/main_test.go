//go:build !windows

package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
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
	if _, _, err := parseQuality("PSNR r:1.2.3 g:1 b:1\nSSIM R:0.9 (1.0) G:0.9 (1.0) B:0.9 (1.0) All:0.9"); err == nil {
		t.Error("malformed psnr accepted")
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

// fakeBin installs a fake ffmpeg and taskset first on PATH. ffmpeg answers
// -benchmark with a utime of 2 s for a scale filter and 1 s without; a psnr
// filter with the two quality lines; anything else copies the PNG fixture to
// its last argument. taskset drops "-c N" and runs the rest.
func fakeBin(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	fix := filepath.Join(dir, "fixture.png")
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for i := range img.Pix {
		img.Pix[i] = uint8(i * 7)
	}
	img.Set(1, 1, color.RGBA{255, 0, 0, 255})
	f, err := os.Create(fix)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	f.Close()
	ffm := `#!/bin/sh
all="$*"
for a; do last="$a"; done
case "$all" in
*-benchmark*)
  case "$all" in
  *threads=16*) echo "bench: utime=2.000s stime=0.100s rtime=0.500s";;
  *filter_threads\ 16*) echo "bench: utime=1.000s stime=0.100s rtime=0.200s";;
  *scale=*) echo "bench: utime=2.000s";;
  *) echo "bench: utime=1.000s";;
  esac;;
*psnr*)
  echo "PSNR r:30.0 g:31.0 b:32.0 average:31"
  echo "SSIM R:0.9 (10.0) G:0.9 (10.0) B:0.9 (10.0) All:0.900000 (10.0)";;
*) cp "` + fix + `" "$last";;
esac
`
	ts := "#!/bin/sh\nshift 2\nexec \"$@\"\n"
	for n, s := range map[string]string{"ffmpeg": ffm, "taskset": ts} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func runCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, errb bytes.Buffer
	c := RootCmd()
	c.SetOut(&out)
	c.SetErr(&errb)
	c.SetArgs(args)
	err := c.Execute()
	return out.String(), err
}

func TestQuality(t *testing.T) {
	fakeBin(t)
	dir := filepath.Join(t.TempDir(), "work")
	out, err := runCmd(t, "quality", "--gt", "in.png", "--dir", dir, "--w", "8", "--h", "8", "--factor", "2")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ground truth in.png -> 8x8, low 4x4, back x2", "| ffmpeg lanczos | 31.00 | 0.9000 |", "| FSR EASU only |", "| FSR EASU+RCAS 0.2 |", "| FSR EASU+RCAS 0.0 |"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	for _, n := range []string{"gt.png", "low.png", "bilinear.png", "fsr-1.png", "fsr0.2.png", "fsr0.png"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Error(err)
		}
	}
}

// wantErr fails unless err holds the text: a guard must fail for ITS reason.
func wantErr(t *testing.T, args []string, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%v: error %v, want one holding %q", args, err, want)
	}
}

func TestQualityRefusals(t *testing.T) {
	fakeBin(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"quality"}, "--gt and --dir are required"},
		{[]string{"quality", "--gt", "x"}, "--gt and --dir are required"},
		{[]string{"quality", "--dir", "y"}, "--gt and --dir are required"},
		{[]string{"quality", "--gt", "x", "--dir", "y", "--factor", "9"}, "outside 1..4"},
		{[]string{"quality", "--gt", "x", "--dir", "y", "--factor", "0.5"}, "outside 1..4"},
		{[]string{"quality", "extra"}, "unknown command"},
		{[]string{"bogus"}, "unknown command"},
	} {
		_, err := runCmd(t, c.args...)
		wantErr(t, c.args, err, c.want)
	}
	// A work directory under a regular file cannot be created.
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := runCmd(t, "quality", "--gt", "x", "--dir", filepath.Join(f, "d"))
	wantErr(t, nil, err, "not a directory")
	// factor bounds are inclusive.
	if _, err := runCmd(t, "quality", "--gt", "x", "--dir", filepath.Join(t.TempDir(), "a"), "--w", "8", "--h", "8", "--factor", "1"); err != nil {
		t.Errorf("factor 1: %v", err)
	}
	if _, err := runCmd(t, "quality", "--gt", "x", "--dir", filepath.Join(t.TempDir(), "b"), "--w", "16", "--h", "16", "--factor", "4"); err != nil {
		t.Errorf("factor 4: %v", err)
	}
}

func TestQualityFFmpegFailures(t *testing.T) {
	// No ffmpeg at all.
	t.Setenv("PATH", t.TempDir())
	_, err := runCmd(t, "quality", "--gt", "x", "--dir", t.TempDir())
	wantErr(t, nil, err, "executable file not found")
	_, err = runCmd(t, "speed", "--rounds", "1")
	wantErr(t, nil, err, "executable file not found")
	// An ffmpeg that fails at its nth call: 2 + 3 conversions, 6 measures.
	dir := t.TempDir()
	fixture := filepath.Join(dir, "fixture.png")
	fx, err := os.Create(fixture)
	if err != nil {
		t.Fatal(err)
	}
	// Every ffmpeg call answers with the metrics lines, so the call that is
	// made to fail is the only thing that can stop the run.
	if err := png.Encode(fx, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	fx.Close()
	cnt := filepath.Join(dir, "n")
	script := "#!/bin/sh\nn=$(cat '" + cnt + "' 2>/dev/null || echo 0)\nn=$((n+1))\necho $n > '" + cnt + "'\n" +
		"[ \"$n\" = \"$FAILAT\" ] && { echo \"FAILED-$n\" >&2; exit 1; }\nfor a; do last=\"$a\"; done\ncp \"$FIXTURE\" \"$last\" 2>/dev/null\n" +
		"echo 'PSNR r:1 g:1 b:1'\necho 'SSIM R:0.9 (1.0) G:0.9 (1.0) B:0.9 (1.0) All:0.9'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/bin:/usr/bin")
	t.Setenv("FIXTURE", fixture)
	for at := 1; at <= 11; at++ {
		os.Remove(cnt)
		t.Setenv("FAILAT", strconv.Itoa(at))
		_, err := runCmd(t, "quality", "--gt", "x", "--dir", filepath.Join(dir, "w"+strconv.Itoa(at)), "--w", "16", "--h", "16")
		wantErr(t, nil, err, "FAILED-"+strconv.Itoa(at))
	}
	// An upscale refusal (zero width) and an unwritable result file.
	os.Remove(cnt)
	t.Setenv("FAILAT", "0")
	_, err = runCmd(t, "quality", "--gt", "x", "--dir", filepath.Join(dir, "z"), "--w", "0", "--h", "16")
	wantErr(t, nil, err, "upscale")
	os.Remove(cnt)
	blocked := filepath.Join(dir, "blocked")
	if err := os.MkdirAll(filepath.Join(blocked, "fsr-1.png"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = runCmd(t, "quality", "--gt", "x", "--dir", blocked, "--w", "16", "--h", "16")
	wantErr(t, nil, err, "fsr-1.png")
	// The metrics of a run that does not fail parse, so nothing above stopped on them.
	os.Remove(cnt)
	if _, err = runCmd(t, "quality", "--gt", "x", "--dir", filepath.Join(dir, "ok"), "--w", "16", "--h", "16"); err != nil {
		t.Errorf("clean run: %v", err)
	}
}

func TestQualityBadLow(t *testing.T) {
	// ffmpeg "succeeds" but writes something that is not a PNG.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\nfor a; do last=\"$a\"; done\necho junk > \"$last\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	_, err := runCmd(t, "quality", "--gt", "x", "--dir", filepath.Join(dir, "w"))
	wantErr(t, nil, err, "unexpected EOF")
	// ffmpeg "succeeds" and writes nothing: the low image cannot be opened.
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = runCmd(t, "quality", "--gt", "x", "--dir", filepath.Join(dir, "v"))
	wantErr(t, nil, err, "low.png")
}

func TestQualityNoMetrics(t *testing.T) {
	fakeBin(t)
	// Replace the fake psnr answer by nothing parsable.
	dir := t.TempDir()
	fix := filepath.Join(t.TempDir(), "f.png")
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	f, _ := os.Create(fix)
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	f.Close()
	s := "#!/bin/sh\nfor a; do last=\"$a\"; done\ncase \"$*\" in *psnr*) echo none;; *) cp '" + fix + "' \"$last\";; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/bin:/usr/bin")
	_, err := runCmd(t, "quality", "--gt", "x", "--dir", filepath.Join(dir, "w"), "--w", "8", "--h", "8")
	wantErr(t, nil, err, "no psnr/ssim")
}

func TestSpeed(t *testing.T) {
	fakeBin(t)
	out, err := runCmd(t, "speed", "--frames", "100", "--rounds", "2")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "1280x720 -> 1920x1080") || !strings.Contains(out, "best of 2") {
		t.Errorf("header: %s", out)
	}
	// (2 s - 1 s) / 100 frames = 10 ms.
	for _, m := range []string{"bilinear", "bicubic", "lanczos"} {
		if !strings.Contains(out, m+"\t10.00\n") {
			t.Errorf("%s not 10.00 ms in\n%s", m, out)
		}
	}
	out, err = runCmd(t, "speed", "--frames", "100", "--rounds", "1", "--core", "3")
	if err != nil || !strings.Contains(out, "lanczos\t10.00") {
		t.Errorf("taskset path: %v %s", err, out)
	}
	// Sixteen threads: elapsed time, (0.5 s - 0.2 s) / 100 frames = 3 ms.
	out, err = runCmd(t, "speed", "--frames", "100", "--rounds", "1", "--threads", "16", "--cpus", "0-3")
	if err != nil || !strings.Contains(out, "lanczos\t3.00") || !strings.Contains(out, "16 thread(s)") || !strings.Contains(out, "elapsed") {
		t.Errorf("threads path: %v %s", err, out)
	}
	// An ffmpeg whose bench line has no elapsed time cannot answer for threads.
	_, err = runCmd(t, "speed", "--rounds", "1", "--threads", "2")
	wantErr(t, nil, err, "no bench line with rtime")
}

func TestSpeedRefusals(t *testing.T) {
	fakeBin(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"speed", "--frames", "0"}, "must be positive"},
		{[]string{"speed", "--rounds", "0"}, "must be positive"},
		{[]string{"speed", "--threads", "0"}, "must be positive"},
		{[]string{"speed", "x"}, "unknown command"},
	} {
		_, err := runCmd(t, c.args...)
		wantErr(t, c.args, err, c.want)
	}
	// ffmpeg that prints no bench line.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	_, err := runCmd(t, "speed", "--rounds", "1")
	wantErr(t, nil, err, "no bench line")
}

func TestWritePNGFailures(t *testing.T) {
	if err := writePNG(filepath.Join(t.TempDir(), "no", "x.png"), image.NewRGBA(image.Rect(0, 0, 1, 1))); err == nil {
		t.Error("missing dir accepted")
	}
	if err := writePNG(filepath.Join(t.TempDir(), "x.png"), image.NewRGBA(image.Rect(0, 0, 0, 0))); err == nil {
		t.Error("empty image accepted")
	}
}

func TestMain_(t *testing.T) {
	code := -1
	osExit = func(c int) { code = c }
	defer func() { osExit = os.Exit }()
	old := os.Args
	defer func() { os.Args = old }()
	os.Args = []string{"fsrbench", "bogus"}
	main()
	if code != 1 {
		t.Errorf("exit %d", code)
	}
}
