//go:build !windows

package cookies

import "errors"

// EncryptsLogin reports whether saved logins are encrypted on this system. Here the file is only
// protected by its permissions: nobody but its owner can read it.
const EncryptsLogin = false

var errNoSeal = errors.New("encrypted logins are not supported on this system")

func seal([]byte) ([]byte, error)   { return nil, errNoSeal }
func unseal([]byte) ([]byte, error) { return nil, errNoSeal }
