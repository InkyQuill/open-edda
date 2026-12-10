package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

// Keep result data and diagnostics separate without global terminal state.
// Commands used directly in tests retain their explicit single-writer contract.
type commandOutput struct {
	io.Writer
	diagnostics io.Writer
	noColor     bool
}

func diagnostics(output io.Writer) io.Writer {
	if out, ok := output.(*commandOutput); ok {
		return out.diagnostics
	}
	if out, ok := output.(*syncOutput); ok {
		return syncDiagnostic{out}
	}
	return output
}
func resultTerminal(output io.Writer) io.Writer {
	if out, ok := output.(*commandOutput); ok {
		return out.Writer
	}
	if out, ok := output.(*syncOutput); ok {
		return resultTerminal(out.writer)
	}
	return output
}
func terminalFD(output io.Writer) (int, bool) {
	f, ok := output.(interface{ Fd() uintptr })
	if !ok {
		return 0, false
	}
	fd := int(f.Fd())
	return fd, term.IsTerminal(fd) && os.Getenv("TERM") != "dumb"
}
func colorEnabled(output io.Writer) bool {
	if out, ok := output.(*commandOutput); ok && out.noColor {
		return false
	}
	if out, ok := output.(*syncOutput); ok {
		return colorEnabled(out.writer)
	}
	_, tty := terminalFD(resultTerminal(output))
	_, noColor := os.LookupEnv("NO_COLOR")
	return tty && !noColor && os.Getenv("COLOR") != "false"
}
func styled(output io.Writer, code, text string) string {
	if !colorEnabled(output) {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}
func heading(output io.Writer, text string) { fmt.Fprintln(output, styled(output, "1", text)) }
func statusLine(output io.Writer, label, value string) {
	fmt.Fprintf(output, "  %-15s %s\n", label, value)
}

// Global presentation flag works before or after the command. Stop at -- so
// a literal path or value after the option terminator remains untouched.
func presentationArgs(args []string) ([]string, bool) {
	result := make([]string, 0, len(args))
	noColor := false
	boolFlags := map[string]bool{"--help": true, "-h": true, "--json": true, "--quiet": true, "--offline": true, "--online": true, "--verbose": true, "--restart": true, "--dry-run": true, "--undo": true, "--password-stdin": true, "--from-draft": true}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			result = append(result, args[i:]...)
			break
		}
		if arg == "--no-color" {
			noColor = true
			continue
		}
		result = append(result, arg)
		if strings.HasPrefix(arg, "--") && !strings.Contains(arg, "=") && !boolFlags[arg] && i+1 < len(args) {
			// Preserve values such as --title --no-color as literal user data.
			i++
			result = append(result, args[i])
		}
	}
	return result, noColor
}
func shortProgress(line string, width int) string {
	// Use a conservative width for non-ASCII paths (two cells per rune), keeping
	// the single updating line from wrapping even in narrow/CJK terminals.
	limit := width - 2
	if limit <= 0 {
		return ""
	}
	if limit < 4 {
		return strings.Repeat(".", limit)
	}
	cells := 0
	var out strings.Builder
	for _, r := range line {
		size := 1
		if r > 127 {
			size = 2
		}
		if cells+size > limit-3 {
			return out.String() + "..."
		}
		out.WriteRune(r)
		cells += size
	}
	return out.String()
}
