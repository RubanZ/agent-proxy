package engine

import (
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Until timestamps were normalized, an OTEL series was keyed by its start time as sent:
// a string verbatim, a bare number as "". Counts saved under those keys must be found
// again, or the first reading after an upgrade is counted twice.
//
// A string start still names one epoch. The "" mark does not: it is the highest total of
// all numeric starts of a session and set of attributes, and which start reached it was
// never saved. It is therefore attributed to at most one epoch, and never to one that is
// already being counted:
//   - an epoch that began after the last old save, or after one known to be new, is new;
//   - one that began before an epoch known to be new is the saved one;
//   - otherwise it is the saved one if its total has reached the mark, and new if not.
//
// Only the last rule can guess wrong, and by no more than the mark: once too low for a
// new epoch that starts at or above it, or once too high for a late lower reading of the
// saved epoch. Its start time would have to predate the upgrade in both cases, unless the
// clock was set back.
//
// Zero padding is searched up to the width of a uint64, and beyond it in every width seen
// since the upgrade, the whole current export included. A saved reading in a longer form,
// sent normalized in an export before any time of that width has been seen, cannot be
// recovered from its hash: it counts once more, and after that its normalized key is known.
//
// The outcome is kept in Counters under keys no series can have. That needs no new state
// field, and a previous version that opens the file preserves it.
var otelUpgradeKey = digest("claude-otel-upgrade")

// The value of a time and the width of its text give the text that was sent, so widths link
// every saved series and event to its normalized form without keeping either. Another value
// never matches, so epochs stay apart. Widths are kept one per numbered key.
//
// A delta is searched by every pair of start and event forms, so the widths are limited in
// number and in total digits; that bounds one search to about 1.5 MB of hashing. An export
// may be 2 MiB, so a time can be longer than that. Once a width did not fit,
// otelWidthsLostKey is set for good, and a reading from before the last old save that is
// not recognized is refused with an error: it may be a saved one in the form not kept.
// Later readings cannot be, and count as usual.
const (
	uint64Digits       = 20
	otelMaxWidths      = 64
	otelMaxWidthDigits = 16 << 10
)

var otelWidthsLostKey = digest("claude-otel-upgrade-widths-lost")
var errOTELUnrecognized = errors.New("OTEL: слишком много форм записи времени; точка до обновления не учтена, чтобы не начислить её повторно")

func otelWidthKey(i int) string { return digest("claude-otel-upgrade-width|" + strconv.Itoa(i)) }

// otelMark is the outcome for one "" mark, stored as Counts{Input: newFrom, Output: 0|1}.
type otelMark struct {
	newFrom    uint64 // earliest start known to be new, 0 when there is none
	attributed bool
}

func otelMarkKey(unnamed string) string { return digest("claude-otel-upgrade|" + unnamed) }
func loadOTELMark(c Counts) otelMark {
	return otelMark{newFrom: uint64(c.Input), attributed: c.Output != 0}
}
func (m otelMark) counts() Counts {
	c := Counts{Input: int64(min(m.newFrom, math.MaxInt64))}
	if m.attributed {
		c.Output = 1
	}
	return c
}

// savedForms lists how a time may have been written: normalized, zero-padded, as sent.
func savedForms(normalized, sent string, widths []int) []string {
	forms := []string{normalized}
	if normalized == "" {
		return forms
	}
	for len(forms[len(forms)-1]) < uint64Digits {
		forms = append(forms, "0"+forms[len(forms)-1])
	}
	for _, w := range widths {
		forms = append(forms, strings.Repeat("0", w-len(normalized))+normalized)
	}
	if len(sent) > uint64Digits && !slices.Contains(widths, len(sent)) {
		forms = append(forms, sent)
	}
	return forms
}

func (s *Store) otelWidths() (widths []int) {
	for i := range otelMaxWidths {
		c, ok := s.db.Counters[otelWidthKey(i)]
		if !ok {
			break
		}
		widths = append(widths, int(c.Input))
	}
	return widths
}

// learnOTELWidths remembers the widths used in an export, on disk before any reading of it
// is counted. Without usage saved by a previous version there is nothing to look for.
func (s *Store) learnOTELWidths(readings []otelReading) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	boundary, ok := s.db.Counters[otelUpgradeKey]
	if !ok {
		boundary.Input = otelSavedUntil(s.db.Usage)
		s.db.Counters[otelUpgradeKey] = boundary
	}
	if boundary.Input == 0 {
		return nil
	}
	widths, fresh, digits := s.otelWidths(), []int{}, 0
	for _, r := range readings {
		for _, sent := range []string{r.sentStart, r.sentEvent} {
			if len(sent) > uint64Digits && !slices.Contains(widths, len(sent)) {
				fresh = append(fresh, len(sent))
			}
		}
	}
	for _, w := range widths {
		digits += w
	}
	slices.Sort(fresh) // the shortest first, whatever the order of points
	added := []string{}
	add := func(key string, value int) {
		s.db.Counters[key] = Counts{Input: int64(value)}
		added = append(added, key)
	}
	for _, w := range slices.Compact(fresh) {
		if len(widths) == otelMaxWidths || digits+w > otelMaxWidthDigits {
			if _, lost := s.db.Counters[otelWidthsLostKey]; !lost {
				add(otelWidthsLostKey, 1)
			}
			break
		}
		add(otelWidthKey(len(widths)), w)
		widths, digits = append(widths, w), digits+w
	}
	if len(added) == 0 {
		return nil
	}
	e := s.saveLocked()
	if e != nil {
		for _, key := range added {
			delete(s.db.Counters, key)
		}
	}
	return e
}

// adoptSavedOTEL moves what the previous key scheme knew about this reading to its
// normalized key. Record saves a cumulative mark together with the reading itself, but
// returns early for a delta it has seen, so that match is saved here.
func (s *Store) adoptSavedOTEL(r otelReading) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	boundary := s.db.Counters[otelUpgradeKey]
	if boundary.Input == 0 {
		return nil
	}
	keyOf := func(start string) string {
		return digest("claude|claude-otel|" + otelSeries(r.session, start, r.dims))
	}
	_, lost := s.db.Counters[otelWidthsLostKey]
	key, unnamed := keyOf(r.start), keyOf("")
	if !r.cumulative {
		seen := digest(key + "|" + r.event)
		if s.db.Seen[seen] {
			return nil
		}
		widths := s.otelWidths()
		events := savedForms(r.event, r.sentEvent, widths)
		for _, form := range append(savedForms(r.start, r.sentStart, widths), "") {
			series := keyOf(form)
			for _, at := range events {
				if s.db.Seen[digest(series+"|"+at)] {
					s.db.Seen[seen] = true
					if e := s.saveLocked(); e != nil {
						delete(s.db.Seen, seen)
						return e
					}
					return nil
				}
			}
		}
		if lost && r.eventNano <= uint64(boundary.Input) {
			return errOTELUnrecognized
		}
		return nil
	}
	if r.start == "" {
		return nil // the key did not change
	}
	for _, form := range savedForms(r.start, r.sentStart, s.otelWidths())[1:] {
		if saved, ok := s.db.Counters[keyOf(form)]; ok {
			s.db.Counters[key] = highWater(s.db.Counters[key], saved)
		}
	}
	if _, counted := s.db.Counters[key]; !counted && lost && r.startNano <= uint64(boundary.Input) {
		return errOTELUnrecognized
	}
	saved, ok := s.db.Counters[unnamed]
	if _, counted := s.db.Counters[key]; counted || !ok {
		return nil
	}
	mark := loadOTELMark(s.db.Counters[otelMarkKey(unnamed)])
	if mark.attributed {
		return nil
	}
	isNew := r.startNano > uint64(boundary.Input)
	if !isNew && mark.newFrom != 0 {
		isNew = r.startNano > mark.newFrom
	} else if !isNew {
		isNew = highWater(r.c, saved) != r.c
	}
	if !isNew {
		mark.attributed = true
		s.db.Counters[key] = saved
	} else if mark.newFrom == 0 || r.startNano < mark.newFrom {
		mark.newFrom = r.startNano
	}
	s.db.Counters[otelMarkKey(unnamed)] = mark.counts()
	return nil
}

func otelSeries(session, start, dims string) string { return session + "|" + start + "|" + dims }

// otelSavedUntil is the end of the second of the last save in Unix ns, as rows keep whole
// seconds; 0 when no OTEL usage was saved.
func otelSavedUntil(rows []UsageRow) int64 {
	var until int64
	for _, r := range rows {
		if r.Source != "claude-otel" {
			continue
		}
		at, e := time.Parse(time.RFC3339, r.Updated)
		if e != nil || at.Unix() < 0 || at.Unix() > math.MaxInt64/int64(time.Second)-1 {
			return math.MaxInt64 // unknown: call no start time certainly new
		}
		until = max(until, at.Add(time.Second).UnixNano())
	}
	return until
}
