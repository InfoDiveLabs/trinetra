package protocol

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestErrorsReadNeedsHostAPI14(t *testing.T) {
	m := scoped([]manifest.Permission{manifest.PermErrorsRead}, nil, nil)
	m.HostAPI = "^1.3"
	errs := PermsMinAPIErrors(m)
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "^1.4") {
		t.Fatalf("^1.3: %v", errs)
	}
	m.HostAPI = "^1.4"
	if errs := PermsMinAPIErrors(m); len(errs) != 0 {
		t.Fatalf("^1.4: %v", errs)
	}
}

func TestErrorMethodsTable(t *testing.T) {
	none := AllowedMethods(nil)
	if !none[MethodReportError] || none[MethodErrors] || none[MethodError] {
		t.Fatalf("no permission: %v", keys(none))
	}
	got := AllowedMethods([]manifest.Permission{manifest.PermErrorsRead})
	if !got[MethodReportError] || !got[MethodErrors] || !got[MethodError] {
		t.Fatalf("errors.read: %v", keys(got))
	}
	for _, m := range []string{MethodReportError, MethodErrors, MethodError} {
		if MethodMinHostAPI[m] != "1.4" {
			t.Errorf("%s min %q", m, MethodMinHostAPI[m])
		}
	}
	if PermissionMinHostAPI[manifest.PermErrorsRead] != "1.4" {
		t.Error("errors.read min")
	}
}

func TestMethodAllowedForErrors(t *testing.T) {
	err := MethodAllowedFor(MethodErrors, "^1.3")
	if !errors.Is(err, ErrPermissionDenied) || !strings.Contains(err.Error(), "^1.4") {
		t.Fatalf("^1.3: %v", err)
	}
	if err := MethodAllowedFor(MethodErrors, "^1.4"); err != nil {
		t.Fatal(err)
	}
}

func TestErrorLimits(t *testing.T) {
	got := []int{MaxErrorGroups, MaxErrorOccurrences, MaxErrorStack, MaxErrorMessage, MaxErrorFields, ErrorReportsPerMinute, ErrorReadsPerMinute}
	want := []int{100, 5, 16 << 10, 2048, 16, 60, 120}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	if MethodReportError != "Plugin.ReportError" || MethodErrors != "Plugin.Errors" || MethodError != "Plugin.Error" {
		t.Fatal("method names")
	}
}

func TestErrorDetailWire(t *testing.T) {
	d := ErrorDetail{ErrorGroup: ErrorGroup{ErrID: "e1", Component: "plugin:x", Level: "ERROR", Message: "m", Count: 2, First: 1, Last: 2},
		Version: "v1", Occurrences: []ErrorOccurrence{{Time: 2, Host: "h", Count: 1}}}
	b, _ := json.Marshal(d)
	want := `{"err_id":"e1","component":"plugin:x","level":"ERROR","message":"m","count":2,"first":1,"last":2,"version":"v1","occurrences":[{"time":2,"host":"h","count":1}]}`
	if string(b) != want {
		t.Fatalf("%s", b)
	}
	var out ErrorDetail
	if err := json.Unmarshal(b, &out); err != nil || !reflect.DeepEqual(out, d) {
		t.Fatalf("round trip %+v %v", out, err)
	}
	r, _ := json.Marshal(ErrorReport{Message: "boom"})
	if string(r) != `{"message":"boom"}` {
		t.Fatalf("%s", r)
	}
}

func TestErrorDetailFitsMessage(t *testing.T) {
	fields := map[string]string{}
	for i := 0; i < MaxErrorFields; i++ {
		fields[strings.Repeat("k", 63)+string(rune('a'+i))] = strings.Repeat("x", 4096)
	}
	d := ErrorDetail{ErrorGroup: ErrorGroup{ErrID: "e", Message: strings.Repeat("x", MaxErrorMessage), Hosts: []string{"h"}},
		Stack: strings.Repeat("x", MaxErrorStack), Version: "v"}
	for i := 0; i < MaxErrorOccurrences; i++ {
		d.Occurrences = append(d.Occurrences, ErrorOccurrence{Time: 1, Host: "h", Count: 1, Fields: fields})
	}
	b, err := json.Marshal(d)
	if err != nil || len(b) >= MaxMessageBytes {
		t.Fatalf("detail %d bytes %v", len(b), err)
	}
	resp := ErrorsResponse{Env: ErrorEnv{Version: "v", OS: "linux", Arch: "amd64", Isolation: "systemd"}}
	for i := 0; i < MaxErrorGroups; i++ {
		resp.Groups = append(resp.Groups, ErrorGroup{ErrID: strings.Repeat("e", 16), Component: "plugin:" + strings.Repeat("c", 64),
			Level: "ERROR", Message: strings.Repeat("x", MaxErrorMessage), Hosts: []string{strings.Repeat("h", 64)}, Count: 1 << 30})
	}
	b, err = json.Marshal(resp)
	if err != nil || len(b) >= MaxMessageBytes {
		t.Fatalf("groups %d bytes %v", len(b), err)
	}
}
