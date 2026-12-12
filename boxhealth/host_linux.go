package boxhealth

import (
	"time"

	"golang.org/x/sys/unix"
)

// adjtimexMaxError asks the kernel, as adjtimex(2) with no change asked
// for, which any account may, for its clock's maximum error.
func adjtimexMaxError() (time.Duration, error) {
	var tx unix.Timex
	if _, err := unix.Adjtimex(&tx); err != nil {
		return 0, err
	}
	return time.Duration(tx.Maxerror) * time.Microsecond, nil
}

func kernelRelease() (string, error) {
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		return "", err
	}
	return unix.ByteSliceToString(u.Release[:]), nil
}
