package radio

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"testing"
)

var updateUIData = flag.Bool("update-ui-data", false, "rewrite ui/src/demo/radioScans.json and ui/src/lib/bondedBlocks.json from this package")

// The isolated demo cannot run this package, so its stored scans carry the
// spans and roll-ups this code computes for them. This test keeps the two
// equal: edit a scan's inputs (channels, observations), then run
// `go test ./internal/radio -run 'TestDemoRadioScans|TestBondedBlocks' -update-ui-data`.
const demoScansPath = "../../ui/src/demo/radioScans.json"

// The UI places the radio's own bonded channel with the same block table the
// scan placement uses; this file is that table, written from bondedBlocks.
const bondedBlocksPath = "../../ui/src/lib/bondedBlocks.json"

type demoChannel struct {
	Channel      int    `json:"channel"`
	MHz          int    `json:"mhz"`
	Availability string `json:"availability"`
}

type demoObservation struct {
	ScanBSS
	Span
}

type demoScan struct {
	DeviceID     int               `json:"device_id"`
	RadioKey     string            `json:"radio_key"`
	MinutesAgo   int               `json:"minutes_ago"`
	Channels     []demoChannel     `json:"channels"`
	Observations []demoObservation `json:"observations"`
	Analysis     ChannelAnalysis   `json:"analysis"`
}

type demoScans struct {
	Note  string     `json:"note"`
	Scans []demoScan `json:"scans"`
}

func TestDemoRadioScansMatchTheAnalysis(t *testing.T) {
	raw, err := os.ReadFile(demoScansPath)
	if err != nil {
		t.Fatal(err)
	}
	var file demoScans
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	for i := range file.Scans {
		scan := &file.Scans[i]
		frequencies := make([]Frequency, 0, len(scan.Channels))
		for _, channel := range scan.Channels {
			frequency := Frequency{Band: BandForMHz(channel.MHz), Channel: channel.Channel, MHz: channel.MHz}
			switch channel.Availability {
			case AvailabilityEnabled:
				frequency.Restricted = ptr(false)
			case AvailabilityRestricted:
				frequency.Restricted = ptr(true)
			}
			frequencies = append(frequencies, frequency)
		}
		rows := make([]ScanBSS, 0, len(scan.Observations))
		for j := range scan.Observations {
			observation := &scan.Observations[j]
			observation.Span = OccupiedSpan(observation.MHz, observation.Width, observation.SecondaryAbove)
			rows = append(rows, observation.ScanBSS)
		}
		scan.Analysis = AnalyseChannels(frequencies, len(frequencies) > 0, rows)
	}
	want := formatDemoScans(t, file)
	if *updateUIData {
		if err := os.WriteFile(demoScansPath, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("%s is out of date with the scan analysis; rerun with -update-ui-data", demoScansPath)
	}
}

func TestBondedBlocksMatchTheUI(t *testing.T) {
	var out bytes.Buffer
	out.WriteString("{\n  \"note\": \"The bonded channel blocks of IEEE 802.11 Annex E as [lowest MHz, width]. Written by `go test ./internal/radio -run TestBondedBlocks -update-ui-data` from internal/radio/score.go; do not edit.\"")
	for _, band := range []string{"5g", "6g"} {
		fmt.Fprintf(&out, ",\n  %q: [", band)
		for i, block := range bondedBlocks[band] {
			if i > 0 {
				out.WriteString(", ")
			}
			fmt.Fprintf(&out, "[%d, %d]", block.from, block.width)
		}
		out.WriteString("]")
	}
	out.WriteString("\n}\n")
	if *updateUIData {
		if err := os.WriteFile(bondedBlocksPath, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(bondedBlocksPath)
	if err != nil || !bytes.Equal(raw, out.Bytes()) {
		t.Fatalf("%s is out of date with bondedBlocks; rerun with -update-ui-data (%v)", bondedBlocksPath, err)
	}
}

// formatDemoScans writes one row per line so a change to the demo reads as a
// small diff.
func formatDemoScans(t *testing.T, file demoScans) []byte {
	t.Helper()
	line := func(value any) string {
		out, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	rows := func(buf *bytes.Buffer, name string, values []any, last bool) {
		buf.WriteString("      " + line(name) + ": [\n")
		for i, value := range values {
			buf.WriteString("        " + line(value))
			if i < len(values)-1 {
				buf.WriteString(",")
			}
			buf.WriteString("\n")
		}
		buf.WriteString("      ]")
		if !last {
			buf.WriteString(",")
		}
		buf.WriteString("\n")
	}
	var buf bytes.Buffer
	buf.WriteString("{\n  \"note\": " + line(file.Note) + ",\n  \"scans\": [\n")
	for i, scan := range file.Scans {
		buf.WriteString("    {\n")
		buf.WriteString("      \"device_id\": " + line(scan.DeviceID) + ", \"radio_key\": " + line(scan.RadioKey) +
			", \"minutes_ago\": " + line(scan.MinutesAgo) + ",\n")
		channels := make([]any, len(scan.Channels))
		for j := range scan.Channels {
			channels[j] = scan.Channels[j]
		}
		rows(&buf, "channels", channels, false)
		observations := make([]any, len(scan.Observations))
		for j := range scan.Observations {
			observations[j] = scan.Observations[j]
		}
		rows(&buf, "observations", observations, false)
		buf.WriteString("      \"analysis\": {\n")
		buf.WriteString("        \"basis\": " + line(scan.Analysis.Basis) + ",\n")
		buf.WriteString("        \"unlisted\": " + line(scan.Analysis.Unlisted) + ",\n")
		buf.WriteString("        \"channels\": [\n")
		for j, row := range scan.Analysis.Channels {
			buf.WriteString("          " + line(row))
			if j < len(scan.Analysis.Channels)-1 {
				buf.WriteString(",")
			}
			buf.WriteString("\n")
		}
		buf.WriteString("        ]\n      }\n    }")
		if i < len(file.Scans)-1 {
			buf.WriteString(",")
		}
		buf.WriteString("\n")
	}
	buf.WriteString("  ]\n}\n")
	return buf.Bytes()
}
