//go:build !linux

package trinetra

func installAppArmor(Exec, string, bool) error { return nil }

func removeAppArmor(Exec) {}

var apparmorRestrictsUserNS = func() bool { return false }
