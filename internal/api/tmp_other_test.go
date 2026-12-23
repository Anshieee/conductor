//go:build !linux

package api

// memoryTemp is Linux's alone (tmp_linux_test.go).
func memoryTemp() (remove func()) { return func() {} }
