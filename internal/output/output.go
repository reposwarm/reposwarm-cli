// Package output handles CLI output formatting (pretty tables, JSON, raw).
package output

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode"

	"github.com/fatih/color"
)

var (
	Bold    = color.New(color.Bold).SprintFunc()
	Green   = color.New(color.FgGreen).SprintFunc()
	Red     = color.New(color.FgRed).SprintFunc()
	Yellow  = color.New(color.FgYellow).SprintFunc()
	Cyan    = color.New(color.FgCyan).SprintFunc()
	Dim     = color.New(color.Faint).SprintFunc()
	Success = color.New(color.FgGreen, color.Bold).SprintFunc()
	Error   = color.New(color.FgRed, color.Bold).SprintFunc()
)

// JSONWritten is set once JSON or JSONLine has printed to stdout, so a
// failing --json command does not print a second document after its own.
var JSONWritten bool

// JSON prints data as indented JSON to stdout.
func JSON(data any) error {
	JSONWritten = true
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(data)
}

// JSONLine prints data as one compact JSON object on its own line (JSON
// Lines), for streams such as --json --wait.
func JSONLine(data any) error {
	JSONWritten = true
	return json.NewEncoder(os.Stdout).Encode(data)
}

// escSeq matches ESC-led terminal sequences: CSI (ESC [ ... final), OSC
// (ESC ] ... BEL or ESC \\), and two-byte escapes.
var escSeq = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b[ -~]?`)

// SafeText drops terminal control codes (ESC sequences, C0 incl. \r, DEL,
// C1) from text that came from the API before it reaches a terminal.
func SafeText(s string) string {
	s = escSeq.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// Table prints a simple table with headers and rows.
func Table(headers []string, rows [][]string) {
	if len(rows) == 0 {
		fmt.Println(Dim("  (no results)"))
		return
	}

	// Calculate column widths
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = len(h)
	}
	for _, row := range rows {
		for i, cell := range row {
			if i < len(widths) && len(cell) > widths[i] {
				widths[i] = len(cell)
			}
		}
	}

	// Print header
	var hdr []string
	for i, h := range headers {
		hdr = append(hdr, Bold(pad(h, widths[i])))
	}
	fmt.Println("  " + strings.Join(hdr, "  "))
	var sep []string
	for _, w := range widths {
		sep = append(sep, strings.Repeat("─", w))
	}
	fmt.Println("  " + Dim(strings.Join(sep, "──")))

	// Print rows
	for _, row := range rows {
		var cells []string
		for i, cell := range row {
			if i < len(widths) {
				cells = append(cells, pad(cell, widths[i]))
			}
		}
		fmt.Println("  " + strings.Join(cells, "  "))
	}
}

func pad(s string, width int) string {
	if len(s) >= width {
		return s
	}
	return s + strings.Repeat(" ", width-len(s))
}

// StatusColor returns a colored status string.
func StatusColor(status string) string {
	lower := strings.ToLower(status)
	switch {
	case lower == "running":
		return Yellow(status)
	case lower == "completed":
		return Green(status)
	case lower == "failed":
		return Red(status)
	case lower == "terminated" || lower == "cancelled":
		return Dim(status)
	default:
		return status
	}
}

// Successf prints a success message.
func Successf(format string, args ...any) {
	fmt.Printf("  %s %s\n", Green("✓"), fmt.Sprintf(format, args...))
}

// Errorf prints an error message to stderr.
func Errorf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "  %s %s\n", Red("✗"), fmt.Sprintf(format, args...))
}

// Infof prints an info message.
func Infof(format string, args ...any) {
	fmt.Printf("  %s %s\n", Cyan("ℹ"), fmt.Sprintf(format, args...))
}
