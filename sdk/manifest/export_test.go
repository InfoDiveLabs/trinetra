package manifest

import "testing"

func grantable(t *testing.T, ps ...Permission) {
	t.Helper()
	old := Permissions
	Permissions = append(append([]Permission(nil), old...), ps...)
	t.Cleanup(func() { Permissions = old })
}
