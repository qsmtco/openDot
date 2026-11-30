package memory

import (
	"errors"
	"io/fs"
	"os"
)

var errNotExist = fs.ErrNotExist

func osRead(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errNotExist
		}
		return nil, err
	}
	return b, nil
}
