//go:build unix

package harness

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func openWithoutFollowing(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENXIO) {
		return nil, fmt.Errorf("open %s: %w", path, ErrNotRegularFile)
	}
	return f, err
}
