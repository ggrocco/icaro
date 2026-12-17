package cdp

import (
	"encoding/json"
	"testing"
)

// FuzzDecode feeds Decode what a hostile computer could send: it never
// panics, and what it accepts has one shape and survives a round trip.
func FuzzDecode(f *testing.F) {
	for _, s := range []string{
		`{"id":1,"result":{}}`, `{"id":2,"error":{"code":-32000,"message":"No node"}}`,
		`{"method":"Page.loadEventFired","params":{"timestamp":1}}`, `{"method":"Icaro.browserExited","params":null}`,
		`{"id":1,"result":null}`, `{"method":"a.b.c"}`, `{"id":9223372036854775807,"result":{"x":[1,{"y":"\u0000"}]}}`, `[]`, ``,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := Decode(b)
		if err != nil {
			return
		}
		if m.IsResponse() == (m.Method != "") {
			t.Fatalf("%q decodes as both or neither: %+v", b, m)
		}
		again, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		back, err := Decode(again)
		if err != nil || back.ID != m.ID || back.Method != m.Method || back.SessionID != m.SessionID || (back.Error == nil) != (m.Error == nil) {
			t.Fatalf("%q -> %s -> %+v, %v", b, again, back, err)
		}
	})
}
