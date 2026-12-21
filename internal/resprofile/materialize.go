package resprofile

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/sched"
)

// MaterializeResult is the CLI/test result of one recomputation.
type MaterializeResult struct {
	Profiles    []bridgedb.ResourceProfileRecord `json:"profiles"`
	SampleCount int                              `json:"sample_count"`
	MinSamples  int                              `json:"min_samples"`
}

// Materialize reads every raw resource sample, deterministically recomputes
// all profiles, and atomically replaces the resource_profiles table. Running
// it twice over unchanged samples produces identical content_hash values.
func Materialize(ctx context.Context, st *bridgedb.Store, policy sched.Policy, minN int) (MaterializeResult, error) {
	if st == nil {
		return MaterializeResult{}, fmt.Errorf("%w: nil store", bridgedb.ErrInvalid)
	}
	samples, err := st.ListResourceSamples(ctx, bridgedb.ResourceSampleFilter{})
	if err != nil {
		return MaterializeResult{}, err
	}
	if minN <= 0 {
		minN = sched.RSSMinSamplesDefault
	}
	profiles := MaterializeSamples(samples, policy, minN)
	if err := st.ReplaceResourceProfiles(ctx, profiles); err != nil {
		return MaterializeResult{}, err
	}
	return MaterializeResult{Profiles: profiles, SampleCount: len(samples), MinSamples: minN}, nil
}

type bucketStats struct {
	class, lane string
	total       int
	accepted    int
	censored    bool
	reasons     map[string]bool
	sources     map[string]bool
	maxRSS      int64
	maxCPU      int64
	maxRusage   int64
	peakProcs   int
	maxAtMS     int64
}

// MaterializeSamples is the pure recomputation core. It consumes only raw
// samples + seed policy (never the previous profile rows), aggregates rusage,
// treats OOM/censored observations as bounds (never normal calibration
// samples), and reuses sched.SummarizeRSS for RSS p50/p90 + seed clamping.
func MaterializeSamples(samples []bridgedb.ResourceSampleRecord, policy sched.Policy, minN int) []bridgedb.ResourceProfileRecord {
	if minN <= 0 {
		minN = sched.RSSMinSamplesDefault
	}
	buckets := map[string]*bucketStats{}
	order := make([]string, 0)
	var rssSamples []sched.RSSSample

	for _, rec := range samples {
		ageS := -1.0
		switch rec.Phase {
		case sched.RSSPhasePlateau:
			ageS = 1
		case sched.RSSPhaseSteady:
			ageS = 3600
		}
		ns := sched.NormalizeRSSSample(sched.RSSSample{
			Version: sched.RSSSampleVersion,
			AtMS:    rec.SampledAtMS,
			Session: rec.SessionID,
			Agent:   rec.Agent,
			Lane:    rec.Lane,
			AgeS:    ageS,
			RSSMB:   rec.RSSMB,
			Procs:   rec.ProcCount,
			Source:  rec.SampleSource,
			OK:      rec.OK,
			Err:     rec.Err,
		})
		key := ns.Class + "\x00" + ns.Lane
		b := buckets[key]
		if b == nil {
			b = &bucketStats{class: ns.Class, lane: ns.Lane, reasons: map[string]bool{}, sources: map[string]bool{}}
			buckets[key] = b
			order = append(order, key)
		}
		b.total++
		if rec.SampleSource != "" {
			b.sources[rec.SampleSource] = true
		}
		if rec.RSSMB > b.maxRSS {
			b.maxRSS = rec.RSSMB
		}
		if rec.CPUMs > b.maxCPU {
			b.maxCPU = rec.CPUMs
		}
		if rec.RusageMaxRSSMB > b.maxRusage {
			b.maxRusage = rec.RusageMaxRSSMB
		}
		if rec.ProcCount > b.peakProcs {
			b.peakProcs = rec.ProcCount
		}
		if rec.SampledAtMS > b.maxAtMS {
			b.maxAtMS = rec.SampledAtMS
		}
		if rec.Censored {
			b.censored = true
			reason := strings.TrimSpace(rec.CensorReason)
			if reason == "" {
				reason = "censored"
			}
			b.reasons[reason] = true
			continue
		}
		if !rec.OK || rec.RSSMB <= 0 {
			continue
		}
		b.accepted++
		// Normalization on ns already carries the derived class/lane/phase.
		ns.RSSMB = rec.RSSMB
		ns.Source = rec.SampleSource
		rssSamples = append(rssSamples, ns)
	}
	sort.Strings(order)

	summaryByKey := map[string]sched.RSSSummary{}
	if len(rssSamples) > 0 {
		rep := sched.SummarizeRSS(policy, rssSamples, minN)
		for _, s := range rep.Keys {
			summaryByKey[s.Class+"\x00"+s.Lane] = s
		}
	}

	profiles := make([]bridgedb.ResourceProfileRecord, 0, len(order))
	for _, key := range order {
		b := buckets[key]
		if b.accepted == 0 {
			b.censored = true
			b.reasons["no_valid_samples"] = true
		}
		seed := policy.ProfileMB(b.class, b.lane)
		if seed <= 0 {
			seed = sched.RSSDefaultSeedMB
		}
		prof := bridgedb.ResourceProfileRecord{
			ProfileKey:       profileKey(b.class, b.lane),
			Agent:            b.class,
			Lane:             b.lane,
			SampleN:          b.total,
			AcceptedN:        b.accepted,
			MaxRSSMB:         b.maxRSS,
			CPUMs:            b.maxCPU,
			RusageMaxRSSMB:   b.maxRusage,
			PeakProcs:        b.peakProcs,
			MaterializedAtMS: b.maxAtMS,
			SampleSource:     joinSorted(b.sources),
			Censored:         b.censored,
			CensorReason:     joinSorted(b.reasons),
		}
		if prof.SampleSource == "" {
			prof.SampleSource = "unknown"
		}
		if sm, ok := summaryByKey[key]; ok {
			prof.P50MB = sm.P50MB
			prof.P90MB = sm.P90MB
			if sm.MaxMB > prof.MaxRSSMB {
				prof.MaxRSSMB = sm.MaxMB
			}
			prof.AcceptedN = sm.N
			prof.EstimateMB = sm.AdoptedMB
			if sm.Calibrated {
				prof.EstimateRef = fmt.Sprintf("sched.rsscal:p90:%s/%s", b.class, laneRef(b.lane))
			} else {
				prof.EstimateRef = fmt.Sprintf("sched.mem1:seed:%s/%s", b.class, laneRef(b.lane))
			}
		} else {
			prof.EstimateMB = seed
			prof.EstimateRef = fmt.Sprintf("sched.mem1:seed:%s/%s", b.class, laneRef(b.lane))
		}
		prof.ContentHash = bridgedb.ResourceProfileContentHash(prof)
		profiles = append(profiles, prof)
	}
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].ProfileKey < profiles[j].ProfileKey })
	return profiles
}

func profileKey(class, lane string) string {
	if lane == "" {
		return class
	}
	return class + "/" + lane
}

func laneRef(lane string) string {
	if lane == "" {
		return "default"
	}
	return lane
}

func joinSorted(m map[string]bool) string {
	if len(m) == 0 {
		return ""
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}
