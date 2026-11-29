// Command covgate is the 100 % coverage gate of a lane whose runner may lack
// the CPU a kernel needs.
//
//	covgate [--needs-cpu FLAG=FILE]... [--cpuinfo /proc/cpuinfo] cover.out
//
// It fails when a block of the profile was never entered. A block in a file
// named by --needs-cpu is excused only when the CPU of this machine lacks
// FLAG, and each excuse is printed as a warning with its statement count: the
// kernel was not measured here, which is not the same as covered.
//
// Why it exists: upscale/easu_perm_amd64.go runs only with AVX-512, and the
// hosted amd64 runners have it or not from one job to the next. A plain
// "total = 100 %" gate was green on the pull request and red on the merge
// commit of the same tree (go-avkit/avkit#149, run 46292291989: 94.4 %).
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

var osExit = os.Exit

func main() {
	if err := RootCmd().Execute(); err != nil {
		osExit(1)
	}
}

// RootCmd builds the command.
func RootCmd() *cobra.Command {
	var (
		needs   []string
		cpuinfo string
	)
	cmd := &cobra.Command{
		Use:          "covgate [flags] profile",
		Short:        "Fail unless every block of a Go coverage profile ran, excusing only what this CPU cannot run",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(cmd.OutOrStdout(), args[0], cpuinfo, needs)
		},
	}
	cmd.Flags().StringArrayVar(&needs, "needs-cpu", nil,
		"FLAG=FILE: blocks of FILE (a path suffix) are excused when the CPU lacks FLAG")
	cmd.Flags().StringVar(&cpuinfo, "cpuinfo", "/proc/cpuinfo", "where the CPU flags are read")
	return cmd
}

// block is one line of a coverage profile.
type block struct {
	file, pos string
	stmts     int
	hit       bool
}

// parseProfile reads a Go coverage profile, merging the lines that repeat a
// block (one per test binary).
func parseProfile(r io.Reader) ([]block, error) {
	sc := bufio.NewScanner(r)
	if !sc.Scan() || !strings.HasPrefix(sc.Text(), "mode: ") {
		return nil, fmt.Errorf("not a coverage profile: no mode line")
	}
	var out []block
	at := map[string]int{}
	for n := 2; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" {
			continue
		}
		// "file:pos stmts count". The fields are padded so that one guard
		// holds the whole shape and nothing below it can index out of range.
		i := max(strings.LastIndexByte(line, ':'), 0)
		file, fields := line[:i], strings.Fields(line[i:])
		f := append(fields, "", "", "")[:3]
		stmts, err1 := strconv.Atoi(f[1])
		count, err2 := strconv.ParseUint(f[2], 10, 64)
		if file == "" || len(fields) != 3 || err1 != nil || err2 != nil || stmts < 0 {
			return nil, fmt.Errorf("line %d: not a block: %q", n, line)
		}
		pos := strings.TrimPrefix(f[0], ":")
		key := file + ":" + pos
		k, seen := at[key]
		if !seen {
			k = len(out)
			at[key] = k
			out = append(out, block{file: file, pos: pos, stmts: stmts})
		}
		out[k].hit = out[k].hit || count > 0
	}
	return out, sc.Err()
}

// cpuFlags reads the feature names of the first CPU of a Linux cpuinfo file
// ("flags" on x86, "Features" on arm64).
func cpuFlags(path string) (map[string]bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("CPU flags unread: %w", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if k = strings.TrimSpace(k); !ok || (k != "flags" && k != "Features") {
			continue
		}
		flags := map[string]bool{}
		for _, f := range strings.Fields(v) {
			flags[f] = true
		}
		return flags, nil
	}
	return nil, fmt.Errorf("CPU flags unread: no flags line in %s", path)
}

func run(w io.Writer, profile, cpuinfo string, needs []string) error {
	f, err := os.Open(profile)
	if err != nil {
		return err
	}
	defer f.Close()
	blocks, err := parseProfile(f)
	if err != nil {
		return err
	}
	// excuse: file suffix -> the flag this CPU lacks.
	excuse := map[string]string{}
	if len(needs) > 0 {
		flags, err := cpuFlags(cpuinfo)
		if err != nil {
			return err
		}
		for _, n := range needs {
			flag, file, ok := strings.Cut(n, "=")
			if !ok || flag == "" || file == "" {
				return fmt.Errorf("--needs-cpu %q: want FLAG=FILE", n)
			}
			if !flags[flag] {
				excuse[file] = flag
				continue
			}
			fmt.Fprintf(w, "covgate: this CPU has %s: %s is held like the rest\n", flag, file)
		}
	}
	var total, hit, red int
	excused := map[string]int{}
	for _, b := range blocks {
		total += b.stmts
		if b.hit {
			hit += b.stmts
			continue
		}
		if s := suffixOf(excuse, b.file); s != "" {
			excused[s] += b.stmts
			continue
		}
		red += b.stmts
		fmt.Fprintf(w, "not covered: %s:%s (%d statement(s))\n", b.file, b.pos, b.stmts)
	}
	fmt.Fprintf(w, "covgate: %d of %d statements ran\n", hit, total)
	for _, n := range needs {
		_, file, _ := strings.Cut(n, "=")
		if c := excused[file]; c > 0 {
			fmt.Fprintf(w, "::warning::%d statement(s) of %s were NOT measured: this CPU has no %s\n", c, file, excuse[file])
			delete(excused, file)
		}
	}
	if total == 0 {
		return fmt.Errorf("the profile holds no statement: nothing was measured")
	}
	if red > 0 {
		return fmt.Errorf("%d statement(s) never ran", red)
	}
	return nil
}

// suffixOf returns the key of m that file ends with, or "".
func suffixOf(m map[string]string, file string) string {
	for s := range m {
		if strings.HasSuffix(file, s) {
			return s
		}
	}
	return ""
}
