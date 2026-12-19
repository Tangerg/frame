package frame

import (
	"strings"
	"unicode/utf8"
)

const maxDiagnosticBytes = 2048

// Diagnostic returns bounded UTF-8 for display. The caller joins the formatter
// and must not hold a lock that the error may need.
func Diagnostic(err error) string {
	if captured := CaptureError(err); captured != nil {
		return captured.Error()
	}
	return ""
}

// CaptureError keeps a bounded display snapshot while preserving the original
// cause for errors.Is and errors.As. Like Diagnostic, it joins the formatter.
func CaptureError(err error) error {
	if err == nil {
		return nil
	}
	if _, captured := err.(*capturedError); captured {
		return err
	}
	return &capturedError{cause: err, detail: diagnosticText(err.Error)}
}

// Error and String methods are caller code. A separate goroutine is necessary
// because recovering a panic cannot resume a goroutine stopped by Goexit.
func diagnosticText(render func() string) string {
	done := make(chan string)
	go func() {
		detail := "frame: diagnostic callback exited without returning"
		defer func() {
			if recover() != nil {
				detail = "frame: diagnostic callback panicked"
			}
			done <- detail
		}()
		detail = boundedDiagnostic(render())
	}()
	return <-done
}

type capturedError struct {
	cause  error
	detail string
}

func (e *capturedError) Error() string { return e.detail }
func (e *capturedError) Unwrap() error { return e.cause }

func boundedDiagnostic(text string) string {
	// Limit normalization work, including a rune crossing the output boundary.
	text = text[:min(len(text), maxDiagnosticBytes+utf8.UTFMax-1)]
	text = strings.ToValidUTF8(text, string(utf8.RuneError))
	if len(text) > maxDiagnosticBytes {
		text = text[:maxDiagnosticBytes]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	// A short name or detail can itself be a slice of an entire input buffer.
	return strings.Clone(text)
}
