//go:build linux

package main

func ScanMemory() (MemoryInfo, error) { return readMemory("/proc") }
