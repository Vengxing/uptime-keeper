//go:build !linux

package main

import "errors"

func ScanDisks() ([]DiskInfo, error) {
	return nil, errors.New("disk discovery requires Linux")
}
