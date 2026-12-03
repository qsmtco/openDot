package opendot

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MissingWakeFiles reports assets that are not regular files in dir.
// An empty dir name is an error: the build must be pointed at the assets.
func MissingWakeFiles(dir string) ([]string, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("asset directory is empty")
	}
	var missing []string
	for _, name := range WakeFiles {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !st.Mode().IsRegular() {
			missing = append(missing, name)
		}
	}
	return missing, nil
}
