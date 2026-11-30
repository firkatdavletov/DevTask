package processes

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// LookPath searches relative to the child's working directory and PATH.
func LookPath(name, dir string, env []string) (string, error) {
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	if !filepath.IsAbs(dir) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		dir = cwd + "/" + dir
	}
	var denied bool
	find := func(path string) string {
		candidate := path
		if !filepath.IsAbs(path) {
			path = dir + "/" + path
		}
		info, err := os.Stat(path)
		if err == nil && !info.IsDir() {
			err = syscall.Access(path, 1) // X_OK
			if err == nil {
				return candidate
			}
		}
		denied = denied || errors.Is(err, os.ErrPermission)
		return ""
	}
	if strings.ContainsRune(name, '/') {
		if path := find(name); path != "" {
			return path, nil
		}
	} else if name != "" {
		if env == nil {
			env = os.Environ()
		}
		value := "/bin:/usr/bin"
		for _, entry := range env {
			if path, ok := strings.CutPrefix(entry, "PATH="); ok {
				value = path
			}
		}
		for _, dir := range strings.Split(value, string(os.PathListSeparator)) {
			candidate := name
			if dir != "" {
				candidate = dir + "/" + name
			}
			if path := find(candidate); path != "" {
				return path, nil
			}
		}
	}
	err := syscall.ENOENT
	if denied {
		err = syscall.EACCES
	}
	return "", &os.PathError{Op: "exec", Path: name, Err: err}
}
