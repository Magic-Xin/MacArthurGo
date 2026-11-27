// Run all tests, including the package-internal tests stored under test/testdata:
//
//	go run ./test/runner -count=1
//
// The overlay makes those tests members of their original production packages
// without placing test files in the production source directories.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ExitCode())
		}
		os.Exit(1)
	}
}

func run() error {
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	unitDir := filepath.Join(root, "test", "testdata", "unit")
	overlay := struct{ Replace map[string]string }{Replace: make(map[string]string)}
	if err := filepath.WalkDir(unitDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		relative, err := filepath.Rel(unitDir, path)
		if err != nil {
			return err
		}
		if !filepath.IsLocal(relative) {
			return fmt.Errorf("invalid test path %q", relative)
		}
		original := filepath.Join(root, relative)
		if _, err := os.Stat(original); !os.IsNotExist(err) {
			return fmt.Errorf("test overlay target must not exist: %s", original)
		}
		overlay.Replace[original] = path
		return nil
	}); err != nil {
		return err
	}
	if len(overlay.Replace) == 0 {
		return errors.New("no package tests found")
	}

	tempDir, err := os.MkdirTemp("", "macarthurgo-tests-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tempDir)
	data, err := json.Marshal(overlay)
	if err != nil {
		return err
	}
	path := filepath.Join(tempDir, "overlay.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		return err
	}

	fmt.Printf("Running tests with %d package test files from test/testdata/unit\n", len(overlay.Replace))
	args := append([]string{"test", "-overlay", path}, os.Args[1:]...)
	args = append(args, "./...")
	command := exec.Command("go", args...)
	command.Dir = root
	command.Stdout, command.Stderr, command.Stdin = os.Stdout, os.Stderr, os.Stdin
	return command.Run()
}

func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("run this command inside the MacArthurGo module")
		}
		dir = parent
	}
}
