//go:build !linux

package boxhealth

import (
	"errors"
	"time"
)

// moteld runs on Linux alone; these let the package build elsewhere.

func adjtimexMaxError() (time.Duration, error) { return 0, errors.New("not Linux") }

func kernelRelease() (string, error) { return "", errors.New("not Linux") }
