//go:build darwin

package security

import "syscall"

const readTermios = syscall.TIOCGETA
const writeTermios = syscall.TIOCSETA
