// Package panel is a rack's layout: widgets placed on a grid, each bound to
// channels by name (§10.1). It is data, not code — the browser builds the rack
// from it — which is what lets a recording carry the rack it was made with.
//
//	{
//	  "title": "Engine bench",
//	  "widgets": [
//	    {"type": "readout", "channel": "EngineData.EngineSpeed", "x": 0, "y": 0, "w": 3, "h": 2},
//	    {"type": "plot", "channels": ["EngineData.EngineSpeed"], "window": 10,
//	     "x": 3, "y": 0, "w": 9, "h": 4}
//	  ]
//	}
//
// A channel is a stream's name and a field's, as the recording has them. The
// grid is 12 columns unless "columns" says otherwise; x, y, w and h are in grid
// cells, the shape gridstack serialises, and every widget lies inside the grid
// and clear of every other.
//
// A panel may instead be a stack of boxes, one to an instrument, which is what
// a rack looks like when it is made of instruments rather than of widgets:
//
//	{
//	  "title": "Bench",
//	  "groups": [
//	    {"instrument": "psu1", "label": "Power supply",
//	     "widgets": [{"type": "setpoint", "channel": "psu1.ch1.v.set", "x": 0, "y": 0, "w": 3, "h": 2}]},
//	    {"instrument": "scope1", "widgets": [...]}
//	  ]
//	}
//
// Each group is its own grid, drawn in the order given, top to bottom, and a
// widget's x and y are its group's rather than the panel's — so a box can be
// moved up or down without rewriting the coordinates of everything under it.
// A group's "instrument" is the name the recording knows it by; what kind of
// instrument it is comes from its control stream and is never stated here,
// where it could be a second opinion and wrong.
//
// A group may be drawn as a faceplate, "style": "faceplate": a strip on the
// left with an icon, the label and a subtitle, a status bound to a channel
// and a few labelled values, and the group's grid beside it rather than under
// it. That is a rack unit as a service rack draws one.
//
// The panel as a whole may be drawn as the front of an instrument rack,
// "style": "rack": the boxes are metal units between two rails, with screens,
// keys and knobs on them. It is the same panel either way, and nothing else in
// it changes with the style.
//
// What a rack program knows that this package does not — which channels can
// be written, and which are waveforms — it says in Rules. The rest is the
// same for every rack: shape, types and placement.
package panel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Panel is a panel file.
type Panel struct {
	Title   string   `json:"title,omitempty"`
	Style   string   `json:"style,omitempty"` // "" or "rack": how the whole panel is drawn
	Columns int      `json:"columns,omitempty"`
	Widgets []Widget `json:"widgets,omitempty"`
	Groups  []Group  `json:"groups,omitempty"`
}

// Group is one instrument's box: its own grid, of the panel's width unless
// it says otherwise.
type Group struct {
	Instrument string   `json:"instrument,omitempty"`
	Label      string   `json:"label,omitempty"`
	Columns    int      `json:"columns,omitempty"`
	Style      string   `json:"style,omitempty"`    // "" or "faceplate"
	Icon       string   `json:"icon,omitempty"`     // faceplate: an icon's name, such as database
	Subtitle   string   `json:"subtitle,omitempty"` // faceplate: the line under the label
	Status     string   `json:"status,omitempty"`   // faceplate: a channel whose text is the state shown
	Info       []Info   `json:"info,omitempty"`     // faceplate: labelled values under the status
	Widgets    []Widget `json:"widgets"`
}

// Info is one labelled value on a faceplate's strip, such as its version.
type Info struct {
	Label   string `json:"label"`
	Channel string `json:"channel"`
}

// Widget is one thing on a grid.
type Widget struct {
	Type     string   `json:"type"`
	Label    string   `json:"label,omitempty"`
	Channel  string   `json:"channel,omitempty"`
	Channels []string `json:"channels,omitempty"`
	Window   float64  `json:"window,omitempty"`  // plot and tile: seconds shown
	Step     float64  `json:"step,omitempty"`    // setpoint, knob and slider: the step it moves in; 0 for any
	Min      float64  `json:"min,omitempty"`     // gauge, knob, slider, ring and bar: the ends of the scale;
	Max      float64  `json:"max,omitempty"`     // both unsaid means 0 to 100
	Options  []Option `json:"options,omitempty"` // enum: the values it offers
	X        int      `json:"x"`
	Y        int      `json:"y"`
	W        int      `json:"w"`
	H        int      `json:"h"`
}

// An Option is one choice an enum offers: the value it sets, and what it is
// called on screen. A value without a label is shown as the number it is.
type Option struct {
	Value float64 `json:"value"`
	Label string  `json:"label,omitempty"`
}

// Rules is what a rack program knows of its channels that a panel's shape
// cannot say. The zero Rules is a rack with nothing to write and no
// waveforms, whose instruments are the first part of a channel's name.
type Rules struct {
	// Instrument is the instrument a channel belongs to; nil takes the part
	// of its name before the first dot.
	Instrument func(channel string) string
	// Settable says whether a channel can be written, and if so whether it is
	// a switch, on or off, rather than a number; nil, that none can.
	Settable func(channel string) (isSwitch, ok bool)
	// SettableExample names a channel that can be set, for a complaint.
	SettableExample string
	// Waveform says whether a channel is one a scope widget draws; nil, none.
	Waveform func(channel string) bool
	// WaveformExample names such a channel, for a complaint.
	WaveformExample string
	// Meter says whether a channel names a multimeter, which a dmm widget
	// draws and drives whole: its reading, its mode and its range; nil, none.
	Meter func(channel string) bool
	// MeterExample names such a channel, for a complaint.
	MeterExample string
	// Analyzer says whether a channel names a logic analyzer, which a logic
	// widget draws and drives whole: its captures, its settings and its trigger;
	// nil, none.
	Analyzer func(channel string) bool
	// AnalyzerExample names such a channel, for a complaint.
	AnalyzerExample string
}

func (r Rules) instrument(c string) string {
	if r.Instrument != nil {
		return r.Instrument(c)
	}
	inst, _, _ := strings.Cut(c, ".")
	return inst
}

// Types is every widget type, in the order a complaint lists them.
var Types = []string{"readout", "gauge", "plot", "scope", "setpoint", "knob", "slider", "enum",
	"toggle", "button", "lamp", "tile", "bar", "ring", "lamps", "dmm", "logic"}

// hasStep, hasScale and hasWindow are the widgets those belong to. A key on a
// widget that has no use for it is refused rather than ignored, for the same
// reason a misspelt key is: it was meant to do something, and it would do
// nothing.
func hasStep(t string) bool { return t == "setpoint" || t == "knob" || t == "slider" }
func hasScale(t string) bool {
	return t == "gauge" || t == "knob" || t == "slider" || t == "ring" || t == "bar"
}
func hasWindow(t string) bool { return t == "plot" || t == "tile" }

var iconName = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// Check is what a rack can know of a panel before it is used — shape, types
// and placement; whether a channel exists is known only once its stream
// does, and the rack says so beside the widget. A file at start and a save
// from the rack are held to the same rules, by this.
func Check(raw []byte, rules Rules) error {
	var p Panel
	dec := json.NewDecoder(bytes.NewReader(raw))
	// A misspelt key is refused rather than ignored: a widget that silently
	// lost its binding would show nothing, and look like a quiet channel.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("something follows the panel's closing brace")
	}
	if p.Style != "" && p.Style != "rack" {
		return fmt.Errorf(`no style %q; a panel is plain, or "rack"`, p.Style)
	}
	if p.Columns < 0 || p.Columns > 48 {
		return fmt.Errorf("%d columns; a panel has 1 to 48, or 12 when unsaid", p.Columns)
	}
	cols := p.Columns
	if cols == 0 {
		cols = 12
	}
	// A panel is either one grid or a stack of boxes, never both: a file
	// saying both would leave the order of the two unstated, and the rack
	// would have to invent it.
	if len(p.Widgets) > 0 && len(p.Groups) > 0 {
		return errors.New(`a panel has either "widgets" or "groups", not both`)
	}
	if len(p.Groups) == 0 {
		return checkWidgets(p.Widgets, cols, "", rules)
	}
	for gi, g := range p.Groups {
		gcols := g.Columns
		if gcols == 0 {
			gcols = cols
		}
		if gcols < 1 || gcols > 48 {
			return fmt.Errorf("group %d (%s): %d columns; a group has 1 to 48, or the panel's when unsaid",
				gi, groupName(g), g.Columns)
		}
		in := fmt.Sprintf("group %d (%s): ", gi, groupName(g))
		if err := checkFace(g, in); err != nil {
			return err
		}
		if err := checkWidgets(g.Widgets, gcols, in, rules); err != nil {
			return err
		}
		if g.Instrument == "" {
			continue
		}
		// A box that names an instrument and holds another's widget is a
		// contradiction inside the file, and so is refused here. Whether the
		// instrument exists is not knowable yet — a panel is written before
		// its streams arrive, and replays against a recording — so that is
		// left to the rack to say beside the box (§10.1).
		for i, w := range g.Widgets {
			for _, c := range append([]string{w.Channel}, w.Channels...) {
				if c == "" {
					continue
				}
				if inst := rules.instrument(c); inst != g.Instrument {
					return fmt.Errorf("%swidget %d (%s): %s is %s's, and the box is %s's",
						in, i, w.Type, c, inst, g.Instrument)
				}
			}
		}
		face := []string{g.Status}
		for _, f := range g.Info {
			face = append(face, f.Channel)
		}
		for _, c := range face {
			if c == "" {
				continue
			}
			if inst := rules.instrument(c); inst != g.Instrument {
				return fmt.Errorf("%sthe faceplate shows %s, which is %s's, and the box is %s's", in, c, inst, g.Instrument)
			}
		}
	}
	return nil
}

// checkFace holds a group's faceplate keys to the style that has them: a box
// drawn as a plain box has no icon to show, and saying it has one is a
// mistake about which box this is.
func checkFace(g Group, in string) error {
	switch g.Style {
	case "":
		if g.Icon != "" || g.Subtitle != "" || g.Status != "" || len(g.Info) > 0 {
			return fmt.Errorf(`%san "icon", a "subtitle", a "status" and "info" belong to a box of "style": "faceplate"`, in)
		}
		return nil
	case "faceplate":
	default:
		return fmt.Errorf(`%sno style %q; a box is plain, or "faceplate"`, in, g.Style)
	}
	if g.Icon != "" && !iconName.MatchString(g.Icon) {
		return fmt.Errorf("%sicon %q: an icon is named in lower case letters, digits and '-'", in, g.Icon)
	}
	if len(g.Info) > 4 {
		return fmt.Errorf("%s%d info lines; a faceplate has room for 4", in, len(g.Info))
	}
	for i, f := range g.Info {
		if f.Label == "" || f.Channel == "" {
			return fmt.Errorf(`%sinfo %d: a line has a "label" and a "channel"`, in, i)
		}
	}
	return nil
}

// groupName is what a group is called in a complaint: the instrument it is
// for, what it is labelled, or that it is neither.
func groupName(g Group) string {
	switch {
	case g.Instrument != "":
		return g.Instrument
	case g.Label != "":
		return g.Label
	}
	return "unnamed"
}

// checkWidgets holds one grid's widgets to their types' rules and to the grid
// itself: each inside it, and clear of every other. in names the box they are
// in, and is empty for a panel that is a single grid.
func checkWidgets(ws []Widget, cols int, in string, rules Rules) error {
	for i, w := range ws {
		where := fmt.Sprintf("%swidget %d (%s)", in, i, w.Type)
		switch w.Type {
		case "readout", "gauge", "lamp", "tile", "ring":
			if w.Channel == "" || len(w.Channels) > 0 {
				return fmt.Errorf(`%s: a %s shows one "channel"`, where, w.Type)
			}
		case "plot":
			if len(w.Channels) == 0 || w.Channel != "" {
				return fmt.Errorf(`%s: a plot draws "channels", a list`, where)
			}
		case "lamps":
			if len(w.Channels) == 0 || w.Channel != "" {
				return fmt.Errorf(`%s: a row of lamps shows "channels", a list`, where)
			}
		case "bar":
			// A bar fills to a fixed scale, or to a second channel: a usage of
			// a total that is itself measured, such as memory of its limit.
			switch {
			case w.Channel != "" && len(w.Channels) == 0:
			case w.Channel == "" && len(w.Channels) == 2:
				if w.Min != 0 || w.Max != 0 {
					return fmt.Errorf(`%s: a bar of a value and its total has no "min" and "max"; the total is the scale`, where)
				}
			default:
				return fmt.Errorf(`%s: a bar shows one "channel" on a scale, or "channels": a value and its total`, where)
			}
		case "scope":
			// A scope draws one channel's acquisitions, so its channel is a
			// scope channel and not one of the accounts around it: scope1.ch1,
			// never scope1.ch1.env or scope1.ch1.vert.vdiv.set.
			if w.Channel == "" || len(w.Channels) > 0 || rules.Waveform == nil || !rules.Waveform(w.Channel) {
				return fmt.Errorf(`%s: a scope draws one "channel", a scope channel%s`, where, example(rules.WaveformExample))
			}
		case "dmm":
			// A multimeter widget is bound to the instrument, not to one of its
			// channels: it reads the meter's reading and sets its mode and
			// range, which are three channels of a layout the rack knows.
			if w.Channel == "" || len(w.Channels) > 0 || rules.Meter == nil || !rules.Meter(w.Channel) {
				return fmt.Errorf(`%s: a dmm draws one "channel", a multimeter%s`, where, example(rules.MeterExample))
			}
		case "logic":
			if w.Channel == "" || len(w.Channels) > 0 || rules.Analyzer == nil || !rules.Analyzer(w.Channel) {
				return fmt.Errorf(`%s: a logic draws one "channel", a logic analyzer%s`, where, example(rules.AnalyzerExample))
			}
		case "setpoint", "toggle", "knob", "slider", "button", "enum":
			// These write, so their channel must be one that can be written,
			// and of the right kind: a toggle and a button switch something on
			// or off, the rest set a number.
			var isSwitch, ok bool
			if rules.Settable != nil {
				isSwitch, ok = rules.Settable(w.Channel)
			}
			if !ok || len(w.Channels) > 0 {
				return fmt.Errorf(`%s: a %s writes one "channel" that can be set%s`, where, w.Type, example(rules.SettableExample))
			}
			if (w.Type == "toggle" || w.Type == "button") != isSwitch {
				return fmt.Errorf("%s: a toggle or a button switches something on or off, such as out.set or "+
					"on.set, and a %s sets a number; %s is neither", where, w.Type, w.Channel)
			}
			if w.Step < 0 {
				return fmt.Errorf("%s: a step of %g", where, w.Step)
			}
			if w.Type == "enum" {
				// One choice is not a choice, and two choices that set the
				// same value are one of them twice.
				if len(w.Options) < 2 {
					return fmt.Errorf(`%s: an enum offers at least two "options"`, where)
				}
				seen := map[float64]bool{}
				for _, o := range w.Options {
					if seen[o.Value] {
						return fmt.Errorf("%s: two options set %g", where, o.Value)
					}
					seen[o.Value] = true
				}
			}
		default:
			return fmt.Errorf(`%s: no widget type %q; there are %s`, where, w.Type, typeList())
		}
		for _, c := range w.Channels {
			if c == "" {
				return fmt.Errorf("%s: one of its channels is empty", where)
			}
		}
		if w.Window < 0 {
			return fmt.Errorf("%s: a window of %g s", where, w.Window)
		}
		if w.Window != 0 && !hasWindow(w.Type) {
			return fmt.Errorf(`%s: only a plot or a tile has a "window"`, where)
		}
		if w.Step != 0 && !hasStep(w.Type) {
			return fmt.Errorf(`%s: only a setpoint, a knob or a slider has a "step"`, where)
		}
		if len(w.Options) > 0 && w.Type != "enum" {
			return fmt.Errorf(`%s: only an enum has "options"`, where)
		}
		// A scale belongs to the widgets that draw one, and must be an
		// interval: a needle on a scale of no width says nothing, and would
		// divide by zero saying it. Both ends unsaid is the 0 to 100 a scale
		// falls back to.
		if w.Min != 0 || w.Max != 0 {
			if !hasScale(w.Type) {
				return fmt.Errorf(`%s: only a gauge, a knob, a slider, a ring or a bar has a "min" and a "max"`, where)
			}
			if w.Max <= w.Min {
				return fmt.Errorf("%s: a scale from %g to %g", where, w.Min, w.Max)
			}
		}
		if w.X < 0 || w.Y < 0 || w.W < 1 || w.H < 1 {
			return fmt.Errorf("%s: placed at %d,%d, %d by %d cells", where, w.X, w.Y, w.W, w.H)
		}
		// A widget off the grid or on top of another would be moved by the
		// layout to somewhere the file does not say, and a rack that is not
		// the panel it was given is the thing a check is for.
		if w.X+w.W > cols {
			return fmt.Errorf("%s: columns %d to %d of a grid of %d", where, w.X, w.X+w.W-1, cols)
		}
		for j, o := range ws[:i] {
			if w.X < o.X+o.W && o.X < w.X+w.W && w.Y < o.Y+o.H && o.Y < w.Y+w.H {
				return fmt.Errorf("%s overlaps widget %d (%s)", where, j, o.Type)
			}
		}
	}
	return nil
}

func example(s string) string {
	if s == "" {
		return ", and this rack has none"
	}
	return " such as " + s
}

func typeList() string {
	q := make([]string, len(Types))
	for i, t := range Types {
		q[i] = fmt.Sprintf("%q", t)
	}
	return strings.Join(q[:len(q)-1], ", ") + " and " + q[len(q)-1]
}

// ReplaceFile writes data to path by way of a file beside it, synced, and a
// rename, keeping the permissions path had: a program that dies mid-save
// leaves the old panel or the new one and never half of each.
func ReplaceFile(path string, data []byte) error {
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
