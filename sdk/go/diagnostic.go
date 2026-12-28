package frame

import (
	"strings"
	"unicode/utf8"
)

const maxDiagnosticBytes = 2048

// Diagnostic returns bounded UTF-8 text for display. It calls err.Error, so
// the caller must not hold a lock the error may need.
func Diagnostic(err error) string {
	if captured := CaptureError(err); captured != nil {
		return captured.Error()
	}
	return ""
}

// CaptureError fixes the text of err now and keeps err for errors.Is and
// errors.As. Like Diagnostic, it calls err.Error.
func CaptureError(err error) error {
	if err == nil {
		return nil
	}
	if _, captured := err.(*capturedError); captured {
		return err
	}
	return &capturedError{cause: err, detail: diagnosticText(err.Error)}
}

func diagnosticText(render func() string) string {
	done := make(chan string)
	// The callback gets its own goroutine, because recover cannot resume one that
	// runtime.Goexit stopped.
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
	text = text[:min(len(text), maxDiagnosticBytes+utf8.UTFMax-1)]
	text = strings.ToValidUTF8(text, string(utf8.RuneError))
	if len(text) > maxDiagnosticBytes {
		text = text[:maxDiagnosticBytes]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return strings.Clone(text)
}
