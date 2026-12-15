package icmpecho

import (
	"bytes"
	"net"
	"testing"
)

func replyOf(v6 bool, req []byte) []byte {
	r := bytes.Clone(req)
	if v6 {
		r[0] = typeEchoReply6
		return r
	}
	r[0] = typeEchoReply4
	r[2], r[3] = 0, 0
	c := checksum(r)
	r[2], r[3] = byte(c>>8), byte(c)
	return r
}

func TestEchoMessageRoundTrip(t *testing.T) {
	payload := []byte("0123456789abcdef0123456789abcdef")
	req4 := marshalEcho(false, 0x1234, 7, payload)
	if len(req4) != 8+32 || req4[0] != 8 || req4[1] != 0 {
		t.Fatalf("v4 request %x", req4)
	}
	if got := checksum(req4); got != 0 {
		t.Fatalf("v4 request does not verify: %#x", got)
	}
	golden := marshalEcho(false, 0x1234, 7, []byte{1, 2, 3, 4})
	want := []byte{0x08, 0x00, 0xe1, 0xbe, 0x12, 0x34, 0x00, 0x07, 1, 2, 3, 4}
	if !bytes.Equal(golden, want) {
		t.Fatalf("golden = %x, want %x", golden, want)
	}
	req6 := marshalEcho(true, 0x1234, 7, payload)
	if req6[0] != 128 || req6[2] != 0 || req6[3] != 0 {
		t.Fatalf("v6 request %x", req6)
	}
	for _, v6 := range []bool{false, true} {
		req := req4
		if v6 {
			req = req6
		}
		seq, ok := parseReply(replyOf(v6, req), v6, false, 0, map[uint16][]byte{7: payload})
		if !ok || seq != 7 {
			t.Fatalf("v6=%v: seq=%d ok=%v", v6, seq, ok)
		}
	}
}

func TestParseReplyRejects(t *testing.T) {
	payload := []byte("0123456789abcdef0123456789abcdef")
	sent := map[uint16][]byte{7: payload}
	good := replyOf(false, marshalEcho(false, 0x1234, 7, payload))
	mut := func(f func(b []byte) []byte) []byte { return f(bytes.Clone(good)) }
	cases := map[string][]byte{
		"empty":       nil,
		"four bytes":  good[:4],
		"seven bytes": good[:7],
		"wrong type":  mut(func(b []byte) []byte { b[0] = 3; return b }),
		"wrong code":  mut(func(b []byte) []byte { b[1] = 1; return b }),
		"wrong seq":   mut(func(b []byte) []byte { b[7] = 9; return b }),
		"wrong data": mut(func(b []byte) []byte {
			b[20] ^= 0xff
			return b
		}),
		"short data": good[:20],
		"oversized":  append(bytes.Clone(good), make([]byte, 2000)...),
		"request":    marshalEcho(false, 0x1234, 7, payload),
	}
	for name, pkt := range cases {
		if _, ok := parseReply(pkt, false, false, 0, sent); ok {
			t.Errorf("%s accepted", name)
		}
	}
	if _, ok := parseReply(good, false, true, 0x4321, sent); ok {
		t.Error("raw path accepted a wrong identifier")
	}
	if seq, ok := parseReply(good, false, true, 0x1234, sent); !ok || seq != 7 {
		t.Errorf("raw with matching id: seq=%d ok=%v", seq, ok)
	}
	if _, ok := parseReply(replyOf(true, marshalEcho(true, 1, 7, payload)), true, false, 0, map[uint16][]byte{7: payload[:8]}); ok {
		t.Error("v6 payload length mismatch accepted")
	}
}

func TestValidateTargets(t *testing.T) {
	for _, s := range []string{"0.0.0.0", "::", "224.0.0.1", "ff02::1", "255.255.255.255"} {
		if Validate(net.ParseIP(s)) == nil {
			t.Errorf("%s allowed", s)
		}
	}
	for _, s := range []string{"127.0.0.1", "::1", "10.0.0.1", "2001:db8::1"} {
		if err := Validate(net.ParseIP(s)); err != nil {
			t.Errorf("%s refused: %v", s, err)
		}
	}
	if Validate(nil) == nil {
		t.Error("nil allowed")
	}
}
