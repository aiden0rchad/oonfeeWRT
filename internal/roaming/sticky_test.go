package roaming

import "testing"

const bucket = int64(5 * 60 * 1000)

// buckets builds consecutive five-minute readings ending at end.
func buckets(end int64, dbm ...float64) []RSSIBucket {
	out := make([]RSSIBucket, len(dbm))
	for i, v := range dbm {
		out[i] = RSSIBucket{TS: end - int64(len(dbm)-1-i)*bucket, AvgDBm: v}
	}
	return out
}

func TestJudge(t *testing.T) {
	now := int64(1_800_000_000_000)
	latest := now - bucket // the newest flushed bucket
	candidate := []Candidate{{BSSID: "02:00:00:00:00:02", SSID: "home", DeviceID: 2}}
	for _, tc := range []struct {
		name      string
		in        StickyInput
		want      string
		wantDwell int64
		wantRuled []bool
	}{
		{name: "weak for exactly the dwell with a candidate is flagged",
			in:   StickyInput{Buckets: buckets(latest, -60, -80, -81, -82), Candidates: candidate},
			want: StickyFlagged, wantDwell: 3 * bucket, wantRuled: []bool{false}},
		{name: "one bucket short of the dwell is weak_short",
			in:   StickyInput{Buckets: buckets(latest, -60, -60, -81, -82), Candidates: candidate},
			want: StickyWeakShort, wantDwell: 2 * bucket},
		{name: "a reading equal to the threshold is not weak",
			in:   StickyInput{Buckets: buckets(latest, -81, -81, -75), Candidates: candidate},
			want: StickyNotWeak},
		{name: "a missing bucket ends the weak run",
			in: StickyInput{Buckets: append(buckets(latest-3*bucket, -80, -80, -80),
				buckets(latest, -80, -80)...), Candidates: candidate},
			want: StickyWeakShort, wantDwell: 2 * bucket},
		{name: "no candidate is weak_no_alternative",
			in:   StickyInput{Buckets: buckets(latest, -80, -80, -80)},
			want: StickyNoAlternative, wantDwell: 3 * bucket},
		{name: "a candidate heard below the threshold is ruled out",
			in: StickyInput{Buckets: buckets(latest, -80, -80, -80),
				Candidates: []Candidate{{BSSID: "b", Reading: &Reading{DBm: -79, At: latest}}}},
			want: StickyNoAlternative, wantDwell: 3 * bucket, wantRuled: []bool{true}},
		{name: "an unmeasured candidate is not ruled out by the measured one",
			in: StickyInput{Buckets: buckets(latest, -80, -80, -80),
				Candidates: []Candidate{{BSSID: "b", Reading: &Reading{DBm: -90}}, {BSSID: "c"}}},
			want: StickyFlagged, wantDwell: 3 * bucket, wantRuled: []bool{true, false}},
		{name: "a stale latest bucket is not judged",
			in:   StickyInput{Buckets: buckets(now-3*bucket-1, -80, -80, -80, -80), Candidates: candidate},
			want: StickyNoReading},
		{name: "a bucket that has not ended by now is not judged",
			in:   StickyInput{Buckets: buckets(now-bucket+1, -80, -80, -80, -80), Candidates: candidate},
			want: StickyNoReading},
		{name: "a stay on another AP cuts the run at the return",
			in:   StickyInput{Buckets: buckets(latest, -80, -80, -80, -80), NotBefore: latest - bucket, Candidates: candidate},
			want: StickyWeakShort, wantDwell: 2 * bucket},
		{name: "a stay elsewhere after the latest bucket leaves nothing to judge",
			in:   StickyInput{Buckets: buckets(latest, -80, -80, -80, -80), NotBefore: latest + bucket, Candidates: candidate},
			want: StickyNoReading},
		{name: "no buckets is not judged",
			in:   StickyInput{Candidates: candidate},
			want: StickyNoReading},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.in.Now, tc.in.BucketMS, tc.in.ThresholdDBm, tc.in.MinDwellMS = now, bucket, -75, 15*60*1000
			got := Judge(tc.in)
			if got.State != tc.want || got.DwellMS != tc.wantDwell {
				t.Fatalf("state %s dwell %d, want %s dwell %d", got.State, got.DwellMS, tc.want, tc.wantDwell)
			}
			for i, ruled := range tc.wantRuled {
				if got.Candidates[i].RuledOut != ruled {
					t.Fatalf("candidate %d ruled out %v, want %v", i, got.Candidates[i].RuledOut, ruled)
				}
			}
			if tc.in.Candidates != nil && len(tc.in.Candidates) > 0 && tc.in.Candidates[0].RuledOut {
				t.Fatal("Judge wrote into its input")
			}
		})
	}
}

func TestJudgeAllowsUnalignedFlushLag(t *testing.T) {
	latest := int64(1_800_000_000_000)
	for _, elapsed := range []int64{2*bucket + 1000, 3*bucket - 1000, 3*bucket + 1000} {
		want := StickyFlagged
		if elapsed > 3*bucket {
			want = StickyNoReading
		}
		got := Judge(StickyInput{Now: latest + elapsed, BucketMS: bucket,
			Buckets: buckets(latest, -85, -85, -85, -85, -85, -85), ThresholdDBm: -75,
			MinDwellMS: 6 * bucket, Candidates: []Candidate{{DeviceID: 2}}})
		if got.State != want {
			t.Errorf("elapsed %d: state %s, want %s", elapsed, got.State, want)
		}
	}
}
