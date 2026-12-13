package reports

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
)

type limitKey struct {
	ID       string      `json:"limit_id"`
	Window   string      `json:"window"`
	Duration json.Number `json:"window_duration_mins"`
	ResetsAt json.Number `json:"resets_at"`
}

type limitChange struct {
	limitKey
	Before   *json.Number `json:"before_used_percent"`
	After    *json.Number `json:"after_used_percent"`
	Consumed *float64     `json:"consumed_percentage_points"`
	Reason   *string      `json:"reason"`
}

type limitWindow struct {
	limitKey
	Known   *float64 `json:"known_percentage_points"`
	Unknown int      `json:"unknown_intervals"`
}

type snapshot struct {
	Buckets map[string]map[string]*snapshotWindow `json:"buckets"`
	Reason  string                                `json:"reason"`
}

type snapshotWindow struct {
	Percent  json.Number `json:"usedPercent"`
	Duration json.Number `json:"windowDurationMins"`
	ResetsAt json.Number `json:"resetsAt"`
}

func unionKeys[V any](left, right map[string]V) []string {
	keys := make(map[string]struct{}, len(left)+len(right))
	for key := range left {
		keys[key] = struct{}{}
	}
	for key := range right {
		keys[key] = struct{}{}
	}
	return slices.Sorted(maps.Keys(keys))
}

func limitChanges(before, after snapshot) []limitChange {
	changes := []limitChange{}
	for _, id := range unionKeys(before.Buckets, after.Buckets) {
		left, right := before.Buckets[id], after.Buckets[id]
		for _, window := range unionKeys(left, right) {
			first, last := left[window], right[window]
			if first == nil && last == nil {
				continue
			}
			reference := first
			if reference == nil {
				reference = last
			}
			change := limitChange{limitKey: limitKey{id, window, reference.Duration, reference.ResetsAt}}
			var start, end float64
			if first != nil {
				change.Before = &first.Percent
				start, _ = first.Percent.Float64()
			}
			if last != nil {
				change.After = &last.Percent
				end, _ = last.Percent.Float64()
			}
			var reason string
			switch {
			case first == nil || last == nil:
				reason = "Нет одного из снимков окна."
			case first.Duration != last.Duration || first.ResetsAt != last.ResetsAt:
				reason = "Окно лимита изменилось или сбросилось."
			case end < start:
				reason = "Показатель расхода уменьшился."
			default:
				delta := roundLimit(end - start)
				change.Consumed = &delta
			}
			if reason != "" {
				change.Reason = &reason
			}
			changes = append(changes, change)
		}
	}
	return changes
}

func roundLimit(value float64) float64 {
	rounded, _ := strconv.ParseFloat(strconv.FormatFloat(value, 'f', 6, 64), 64)
	return rounded
}
