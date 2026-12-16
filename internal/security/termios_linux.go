//go:build linux

package security

import "syscall"

const readTermios = syscall.TCGETS
const writeTermios = syscall.TCSETS
