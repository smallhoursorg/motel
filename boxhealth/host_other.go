//go:build !linux

package boxhealth

import "errors"

// moteld runs on Linux alone; these let the package build elsewhere.

func adjtimexSynced() (bool, error) { return false, errors.New("not Linux") }

func kernelRelease() (string, error) { return "", errors.New("not Linux") }
