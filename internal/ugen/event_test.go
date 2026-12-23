package ugen

import (
	"maps"
	"strings"
	"testing"
)

const attachEvent = "!system=USB subsystem=DEVICE type=ATTACH ugen=ugen0.2 cdev=ugen0.2 vendor=0x0627 product=0x0001 devclass=0x00 " +
	`devsubclass=0x00 sernum="68284-0000:00:02.0-1" release=0x0000 mode=host port=5 parent=ugen0.1` + "\n"

func TestParseEvent(t *testing.T) {
	tests := []struct {
		name, in string
		want     map[string]string // nil if not a USB notification
	}{
		{"attach", attachEvent, map[string]string{
			"system": "USB", "subsystem": "DEVICE", "type": "ATTACH", "ugen": "ugen0.2", "cdev": "ugen0.2",
			"vendor": "0x0627", "product": "0x0001", "devclass": "0x00", "devsubclass": "0x00",
			"sernum": "68284-0000:00:02.0-1", "release": "0x0000", "mode": "host", "port": "5", "parent": "ugen0.1",
		}},
		{"escaped quotes", `!system=USB sernum="a \"b\" \\ c=d" port=1`, map[string]string{"system": "USB", "sernum": `a "b" \ c=d`, "port": "1"}},
		{"empty values", `!system=USB sernum="" ugen= port=1`, map[string]string{"system": "USB", "sernum": "", "ugen": "", "port": "1"}},
		{"NUL terminated", "!system=USB type=DETACH\n\x00", map[string]string{"system": "USB", "type": "DETACH"}},
		{"unterminated quote", `!system=USB sernum="abc`, map[string]string{"system": "USB", "sernum": "abc"}},
		{"trailing backslash", `!system=USB sernum="abc\`, map[string]string{"system": "USB", "sernum": `abc\`}},
		{"other system", "!system=DEVFS subsystem=CDEV type=CREATE cdev=ugen0.2\n", nil},
		{"driver attach", "+umass0 at bus=0 hubaddr=1 on uhub0\n", nil},
		{"nomatch", "? at bus=0 on uhub0\n", nil},
		{"empty", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseEvent(tt.in)
			if ok != (tt.want != nil) {
				t.Fatalf("ok = %v", ok)
			}
			if ok && !maps.Equal(got, tt.want) {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// eventString formats vars as the kernel does, with every value quoted.
func eventString(vars map[string]string) string {
	var b strings.Builder
	b.WriteByte('!')
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	for k, v := range vars {
		b.WriteString(k + `="` + escape.Replace(v) + `" `)
	}
	return b.String()
}

func FuzzParseEvent(f *testing.F) {
	f.Add(attachEvent)
	f.Add(`!system=USB sernum="a \"b\" \\ c=d" port=1`)
	f.Add("!system=USB type=DETACH\n\x00")
	f.Add(`!system=USB sernum="abc\`)
	f.Add("!system=DEVFS subsystem=CDEV type=CREATE cdev=ugen0.2\n")
	f.Add("+umass0 at bus=0 hubaddr=1 on uhub0\n")
	f.Fuzz(func(t *testing.T, s string) {
		vars, ok := parseEvent(s)
		if ok != (vars["system"] == "USB") {
			t.Fatalf("ok = %v for system %q", ok, vars["system"])
		}
		if !ok {
			return
		}
		again, ok := parseEvent(eventString(vars))
		if !ok || !maps.Equal(again, vars) {
			t.Errorf("reparsed as %q, want %q", again, vars)
		}
	})
}
