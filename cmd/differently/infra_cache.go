package main

import (
	"errors"
	"os"
	"path/filepath"
)

// differentlyHome is the folder Differently keeps per-user state in:
// $DIFFERENTLY_HOME, or ~/.differently.
func differentlyHome() (string, error) {
	if home := os.Getenv("DIFFERENTLY_HOME"); home != "" {
		return filepath.Abs(home)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("cannot find your home folder; set DIFFERENTLY_HOME")
	}
	return filepath.Join(home, ".differently"), nil
}

// infraRenderDir is where differently cloud render writes when no other
// folder is named: <home>/cache/<installation>/rendered, one folder per
// target inside it. The installation is checked by normalize (a label value),
// so it is safe as a folder name. Nothing there is a source of truth;
// deleting it loses nothing that render cannot write again.
func infraRenderDir(f infraFile) (string, error) {
	home, err := differentlyHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "cache", f.Installation, "rendered"), nil
}
