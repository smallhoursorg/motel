package boxhealth

import "golang.org/x/sys/unix"

// adjtimexSynced asks the kernel, as adjtimex(2) with no change asked
// for, which any account may: the clock is synchronised when the
// kernel says neither TIME_ERROR nor STA_UNSYNC, as timedatectl's
// "System clock synchronized" does.
func adjtimexSynced() (bool, error) {
	var tx unix.Timex
	state, err := unix.Adjtimex(&tx)
	if err != nil {
		return false, err
	}
	return state != unix.TIME_ERROR && tx.Status&unix.STA_UNSYNC == 0, nil
}

func kernelRelease() (string, error) {
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		return "", err
	}
	return unix.ByteSliceToString(u.Release[:]), nil
}
