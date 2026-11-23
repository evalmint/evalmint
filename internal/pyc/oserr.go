package pyc

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// OSError formats err like Python's str(OSError): "[Errno 2] No such file or directory: 'x'".
func OSError(err error, filename string) string {
	var errno syscall.Errno
	if errors.Is(err, exec.ErrNotFound) {
		errno = syscall.ENOENT
	} else if !errors.As(err, &errno) {
		return err.Error()
	}
	msg := errno.Error()
	if r, size := utf8.DecodeRuneInString(msg); size > 0 {
		msg = string(unicode.ToUpper(r)) + msg[size:]
	}
	return fmt.Sprintf("[Errno %d] %s: %s", int(errno), msg, StrRepr(filename))
}

// FileError wraps an OS error with Python's message, so callers can tell it from a
// validation error (Python's FileNotFoundError and other OSError subclasses).
type FileError struct {
	Err  error
	Name string
}

func (e *FileError) Error() string { return OSError(e.Err, e.Name) }
func (e *FileError) Unwrap() error { return e.Err }
