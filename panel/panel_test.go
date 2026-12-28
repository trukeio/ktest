package panel

import (
	"strings"
	"testing"
)

// TestFaceplate holds a box drawn as a faceplate, and the widgets a service
// rack is made of, to their rules under the zero Rules: a rack that writes
// nothing and has no waveforms.
func TestFaceplate(t *testing.T) {
	good := `{"title": "services", "groups": [
		{"instrument": "db", "label": "Database", "style": "faceplate", "icon": "database",
		 "subtitle": "PostgreSQL", "status": "db.state.status",
		 "info": [{"label": "Version", "channel": "db.state.version"}, {"label": "Uptime", "channel": "db.docker.uptime"}],
		 "widgets": [
			{"type": "bar", "label": "Connections", "channels": ["db.metrics.conn", "db.metrics.conn_max"], "x": 0, "y": 0, "w": 3, "h": 2},
			{"type": "tile", "label": "Commits", "channel": "db.metrics.commits", "window": 60, "x": 3, "y": 0, "w": 3, "h": 2},
			{"type": "ring", "channel": "db.docker.cpu", "max": 400, "x": 6, "y": 0, "w": 2, "h": 2},
			{"type": "bar", "channel": "db.docker.mem_pct", "x": 8, "y": 0, "w": 2, "h": 2},
			{"type": "lamps", "channels": ["db.probe.SQL"], "x": 10, "y": 0, "w": 2, "h": 2}
		]}
	]}`
	if err := Check([]byte(good), Rules{}); err != nil {
		t.Fatalf("a good panel: %v", err)
	}
	for _, tc := range []struct{ name, from, to, want string }{
		{"an unknown style", `"style": "faceplate"`, `"style": "rack"`, `no style "rack"`},
		{"faceplate keys on a plain box", `"style": "faceplate", `, ``, `belong to a box of "style": "faceplate"`},
		{"an icon that is not a name", `"icon": "database"`, `"icon": "Data Base"`, `icon "Data Base"`},
		{"another's status", `"status": "db.state.status"`, `"status": "web.state.status"`, "the faceplate shows web.state.status"},
		{"an info line without a channel", `"channel": "db.state.version"`, `"channel": ""`, `info 0: a line has a "label" and a "channel"`},
		{"a bar of three channels", `"db.metrics.conn_max"]`, `"db.metrics.conn_max", "db.metrics.x"]`, "a bar shows one"},
		{"a bar of a total with a scale", `"db.metrics.conn_max"], "x"`, `"db.metrics.conn_max"], "max": 5, "x"`, "the total is the scale"},
		{"a tile of two channels", `"channel": "db.metrics.commits"`, `"channels": ["db.metrics.commits"]`, "a tile shows one"},
		{"a window on a ring", `"max": 400`, `"max": 400, "window": 5`, `only a plot or a tile has a "window"`},
		{"lamps without channels", `"channels": ["db.probe.SQL"]`, `"channels": []`, "a row of lamps shows"},
		{"an empty lamp", `"channels": ["db.probe.SQL"]`, `"channels": ["db.probe.SQL", ""]`, "one of its channels is empty"},
		{"a setpoint on a rack that writes nothing", `"type": "tile", "label": "Commits", "channel": "db.metrics.commits", "window": 60`,
			`"type": "setpoint", "channel": "db.metrics.commits"`, "this rack has none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := strings.Replace(good, tc.from, tc.to, 1)
			if bad == good {
				t.Fatalf("the case changed nothing")
			}
			err := Check([]byte(bad), Rules{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// TestStyle holds a panel's own style to the ones there are, whichever of the
// two shapes the panel has.
func TestStyle(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{"style": "rack", "widgets": []}`, ""},
		{`{"style": "rack", "groups": [{"widgets": []}]}`, ""},
		{`{"style": "", "widgets": []}`, ""},
		{`{"style": "faceplate", "widgets": []}`, `no style "faceplate"`},
	} {
		err := Check([]byte(tc.raw), Rules{})
		if tc.want == "" && err != nil {
			t.Errorf("%s: %v", tc.raw, err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: got %v, want an error naming %q", tc.raw, err, tc.want)
		}
	}
}

// TestMeter holds a dmm widget to its rule: one channel, a multimeter, and a
// rack that has none refuses it.
func TestMeter(t *testing.T) {
	rules := Rules{Meter: func(c string) bool { return !strings.Contains(c, ".") }, MeterExample: "dmm1"}
	good := `{"groups": [{"instrument": "dmm1", "widgets": [
		{"type": "dmm", "channel": "dmm1", "x": 0, "y": 0, "w": 6, "h": 5}]}]}`
	if err := Check([]byte(good), rules); err != nil {
		t.Fatalf("a good panel: %v", err)
	}
	for _, tc := range []struct{ name, from, to string }{
		{"a channel of the meter", `"channel": "dmm1"`, `"channel": "dmm1.meas.value"`},
		{"no channel", `"channel": "dmm1", `, ``},
		{"a list", `"channel": "dmm1"`, `"channels": ["dmm1"]`},
	} {
		bad := strings.Replace(good, tc.from, tc.to, 1)
		if err := Check([]byte(bad), rules); err == nil || !strings.Contains(err.Error(), "a dmm draws one") {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	if err := Check([]byte(good), Rules{}); err == nil {
		t.Error("a rack with no multimeters took a dmm widget")
	}
}

// TestAnalyzer holds a logic widget to its rule, which is a dmm's.
func TestAnalyzer(t *testing.T) {
	rules := Rules{Analyzer: func(c string) bool { return !strings.Contains(c, ".") }, AnalyzerExample: "la1"}
	good := `{"groups": [{"instrument": "la1", "widgets": [
		{"type": "logic", "channel": "la1", "x": 0, "y": 0, "w": 12, "h": 6}]}]}`
	if err := Check([]byte(good), rules); err != nil {
		t.Fatalf("a good panel: %v", err)
	}
	bad := strings.Replace(good, `"channel": "la1"`, `"channel": "la1.logic.d0"`, 1)
	if err := Check([]byte(bad), rules); err == nil || !strings.Contains(err.Error(), "such as la1") {
		t.Errorf("a channel of the analyzer: %v", err)
	}
	if err := Check([]byte(good), Rules{}); err == nil {
		t.Error("a rack with no analyzers took a logic widget")
	}
}
