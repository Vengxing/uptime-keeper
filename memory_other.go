//go:build !linux

package main

import "errors"

func ScanMemory() (MemoryInfo, error) {
	return MemoryInfo{}, errors.New("memory discovery requires Linux")
}
