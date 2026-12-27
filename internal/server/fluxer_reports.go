// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"pakka/internal/discord"
)

type reportSnapshot struct {
	At    time.Time
	Total int
	Items []struct {
		Receipt *string
		Reports int
		Queue   string
	}
}

// Read only on authenticated staff requests. Never persist snapshots in
// the event history, where resolved reports could survive indefinitely.
func fluxerReports(path string) []discord.StaffEvent {
	if path == "" {
		return nil
	}
	now := time.Now().UTC()
	unavailable := []discord.StaffEvent{{ID: "fluxer-unavailable", Stream: "moderation", At: now, Message: "Community report queue unavailable. Check pending reports directly."}}
	f, err := os.Open(path)
	if err != nil {
		return unavailable
	}
	defer f.Close()
	const limit = 16384
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return unavailable
	}
	snap := reportSnapshot{Total: -1}
	dec := json.NewDecoder(io.LimitReader(f, limit+1))
	dec.DisallowUnknownFields()
	if dec.Decode(&snap) != nil || dec.Decode(new(any)) != io.EOF || snap.Items == nil ||
		snap.At.After(now.Add(10*time.Second)) || now.Sub(snap.At) > 2*time.Minute ||
		len(snap.Items) != min(snap.Total, 50) {
		return unavailable
	}
	var events []discord.StaffEvent
	for i, item := range snap.Items {
		if item.Reports < 1 || (item.Queue != "urgent" && item.Queue != "review" && item.Queue != "standard") {
			return unavailable
		}
		id := fmt.Sprintf("fluxer-incomplete-%d", i)
		label := "Missing receipt"
		if item.Receipt != nil {
			n, err := strconv.ParseUint(*item.Receipt, 10, 64)
			if err != nil || n == 0 || strconv.FormatUint(n, 10) != *item.Receipt {
				return unavailable
			}
			id = "fluxer-" + *item.Receipt
			label = "Receipt " + *item.Receipt
		} else if item.Queue == "standard" {
			return unavailable
		}
		events = append(events, discord.StaffEvent{ID: id, At: snap.At, Stream: "moderation",
			Message: fmt.Sprintf("Community report (%s) · %s · %d pending", item.Queue, label, item.Reports)})
	}
	if snap.Total > len(events) {
		events = append(events, discord.StaffEvent{ID: "fluxer-overflow", At: snap.At, Stream: "moderation", Message: fmt.Sprintf("Showing 50 of %d pending Community incidents. Check the full queue.", snap.Total)})
	}
	return events
}
