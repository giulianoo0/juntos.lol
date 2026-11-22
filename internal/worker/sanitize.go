package worker

import (
	"strings"
	"unicode/utf8"
)

// What a worker reports goes to Redis, to rooms and to browsers; a worker is
// trusted with bytes, not with how much of everything else it may write.
const (
	maxReportedTorrents = 64
	maxReportedLeases   = 64
	maxReportedRuns     = 64
	maxReportedLives    = 16
	maxListedFiles      = 4096
	maxNameBytes        = 512
	maxPathBytes        = 2048
	maxCodeBytes        = 64
	maxDetailBytes      = 1024
	maxSummaryBytes     = 256 << 10
	maxShortBytes       = 128
)

// clamp trims a heartbeat to what the server will ever look at.
func (hb *Heartbeat) clamp() {
	hb.Version = clip(hb.Version, maxShortBytes)
	hb.PublicBase = ""
	if len(hb.Torrents) > maxReportedTorrents {
		hb.Torrents = hb.Torrents[:maxReportedTorrents]
	}
	for i := range hb.Torrents {
		t := &hb.Torrents[i]
		t.Infohash = strings.ToLower(t.Infohash)
		t.Name = clip(t.Name, maxNameBytes)
		t.Phase = clip(t.Phase, maxShortBytes)
		if len(t.Leases) > maxReportedLeases {
			t.Leases = t.Leases[:maxReportedLeases]
		}
	}
	if r := hb.Remux; r != nil {
		r.FFmpeg = clip(r.FFmpeg, maxShortBytes)
		if len(r.AudioCodecs) > 16 {
			r.AudioCodecs = r.AudioCodecs[:16]
		}
		if len(r.Runs) > maxReportedRuns {
			r.Runs = r.Runs[:maxReportedRuns]
		}
		for i := range r.Runs {
			r.Runs[i].RunID = clip(r.Runs[i].RunID, maxShortBytes)
			r.Runs[i].State = clip(r.Runs[i].State, maxShortBytes)
			r.Runs[i].Error = clip(r.Runs[i].Error, maxDetailBytes)
		}
		if len(r.Lives) > maxReportedLives {
			r.Lives = r.Lives[:maxReportedLives]
		}
		for i := range r.Lives {
			l := &r.Lives[i]
			l.RoomID = clip(l.RoomID, maxShortBytes)
			l.State.State = clip(l.State.State, maxShortBytes)
			l.State.Code = code(l.State.Code)
			l.State.Detail = clip(l.State.Detail, maxDetailBytes)
		}
	}
}

// clamp trims a result: the listing a browser is shown, the error code it
// branches on, and the summary kept for it.
func (r *Result) clamp() {
	r.Error = code(r.Error)
	r.Detail = clip(r.Detail, maxDetailBytes)
	r.Infohash = clip(r.Infohash, maxShortBytes)
	r.Name = clip(r.Name, maxNameBytes)
	if len(r.Files) > maxListedFiles {
		r.Files = r.Files[:maxListedFiles]
	}
	for i := range r.Files {
		r.Files[i].Name = clip(r.Files[i].Name, maxNameBytes)
		r.Files[i].Path = clip(r.Files[i].Path, maxPathBytes)
	}
	if len(r.Summary) > maxSummaryBytes {
		r.Summary = nil
		if r.OK {
			r.OK, r.Error = false, "summary_too_large"
		}
	}
}

// clip cuts s to at most n bytes on a rune boundary, dropping invalid UTF-8.
func clip(s string, n int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// code keeps an error code to the shape the site branches on.
func code(s string) string {
	s = clip(s, maxCodeBytes)
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return "worker_error"
		}
	}
	return s
}
