package fleet

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestLiveUpdateWithoutUpdateDecodes(t *testing.T) {
	old := `{"sent_at":5,"version":"0.6.0","snapshot":{},"outbox":{"bytes":1,"unacked":0,"next_seq":2,"acked_seq":1},"managed":{"version":3,"applied":true}}`
	var lu LiveUpdate
	if err := json.Unmarshal([]byte(old), &lu); err != nil {
		t.Fatal(err)
	}
	if lu.Update != nil || lu.Version != "0.6.0" || lu.Managed == nil {
		t.Fatalf("decoded %+v", lu)
	}
	b, _ := json.Marshal(LiveUpdate{Version: "0.6.0"})
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(b, &raw)
	if _, ok := raw["update"]; ok {
		t.Fatalf("nil Update must be omitted: %s", b)
	}
}

func fullReport() *UpdateReport {
	return &UpdateReport{
		Proto: 1, Arch: "arm64", Channel: "beta", Accept: true, Running: "0.7.0", Floor: "0.6.0",
		Binaries: []string{"trinetra", "trinetra-web"},
		Pending:  &UpdatePendingReport{Version: "0.7.1", Phase: "swapped", Origin: "fleet:r1"},
		Last:     &UpdateResultReport{Version: "0.7.0", From: "0.6.0", Outcome: "committed", Detail: "d", At: 99, Origin: "fleet:r0"},
		Bad:      []string{"0.6.5"},
		Offer:    &OfferReport{RolloutID: "r1", Version: "0.7.1", State: "error", Class: "verify", Error: "bad sig", At: 100},
	}
}

func TestUpdateReportRoundTrip(t *testing.T) {
	in := LiveUpdate{SentAt: 1, Version: "0.7.0", Update: fullReport()}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out LiveUpdate
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in.Update, out.Update) {
		t.Fatalf("round trip:\n in %+v\nout %+v", in.Update, out.Update)
	}
}

func TestOfferFrameRoundTrip(t *testing.T) {
	data, _ := json.Marshal(UpdateOfferData{RolloutID: "r1", Version: "0.7.1", Expires: 12345})
	b, _ := json.Marshal(Frame{Type: FrameUpdateOffer, Data: data})
	var f Frame
	if err := json.Unmarshal(b, &f); err != nil || f.Type != "update_offer" {
		t.Fatalf("frame %+v %v", f, err)
	}
	var o UpdateOfferData
	if err := json.Unmarshal(f.Data, &o); err != nil || o != (UpdateOfferData{RolloutID: "r1", Version: "0.7.1", Expires: 12345}) {
		t.Fatalf("offer %+v %v", o, err)
	}
	cd, _ := json.Marshal(UpdateCancelData{RolloutID: "r1"})
	cb, _ := json.Marshal(Frame{Type: FrameUpdateCancel, Data: cd})
	var cf Frame
	var c UpdateCancelData
	if err := json.Unmarshal(cb, &cf); err != nil || cf.Type != "update_cancel" || json.Unmarshal(cf.Data, &c) != nil || c.RolloutID != "r1" {
		t.Fatalf("cancel %+v %+v", cf, c)
	}
}

func TestLiveUpdateUnknownFieldsIgnored(t *testing.T) {
	b, _ := json.Marshal(LiveUpdate{SentAt: 1, Version: "0.7.0", Update: fullReport()})
	type oldLiveUpdate struct {
		SentAt  int64           `json:"sent_at"`
		Version string          `json:"version"`
		Managed *ManagedReport  `json:"managed,omitempty"`
		Outbox  OutboxStats     `json:"outbox"`
		Raw     json.RawMessage `json:"snapshot"`
	}
	var o oldLiveUpdate
	if err := json.Unmarshal(b, &o); err != nil || o.Version != "0.7.0" || o.SentAt != 1 {
		t.Fatalf("old master decode: %+v %v", o, err)
	}
}
