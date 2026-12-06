//go:build !linux

package variants

func platformName() string { return "other" }
