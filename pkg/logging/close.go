package logging

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
)

// Close closes what the caller is done with. An error cannot change what
// happens next, so it goes to the debug log. Closing twice is not an error.
func Close(closers ...io.Closer) {
	for _, c := range closers {
		err := c.Close()
		if err == nil || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) {
			continue
		}
		slog.Debug("closing failed", "error", err)
	}
}
