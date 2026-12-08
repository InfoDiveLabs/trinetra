//go:build !linux

package trinetra

func installAppArmor(Exec, string) error { return nil }

func removeAppArmor(Exec) {}
