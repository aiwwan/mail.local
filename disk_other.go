//go:build !darwin && !linux

package main

func diskFreeBytes(path string) uint64  { return 0 }
func diskTotalBytes(path string) uint64 { return 0 }
