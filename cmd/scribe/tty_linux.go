//go:build linux

package main

import "golang.org/x/sys/unix"

// ioctlReadTermios reads a terminal's settings (Linux name).
const ioctlReadTermios = unix.TCGETS
