package publicimap

import (
	"sort"

	imap "github.com/emersion/go-imap/v2"
	"icloud-api/internal/domain"
)

type numRange struct {
	start uint32
	stop  uint32
}

func (s *Session) setMessages(messages []domain.ArchivedMailboxMessage) {
	sort.Slice(messages, func(i, j int) bool { return messages[i].MailboxUID < messages[j].MailboxUID })
	s.messages = messages
	s.uids = make([]uint32, len(messages))
	for i := range messages {
		s.uids[i] = messages[i].MailboxUID
	}
}

// normalizeNumRanges converts an IMAP NumSet into sorted, merged, disjoint
// closed intervals in [1, maximum].
func normalizeNumRanges(set imap.NumSet, maximum uint32) []numRange {
	if maximum == 0 || set == nil {
		return nil
	}
	var raw []numRange
	appendRange := func(start, stop uint32) {
		if start == 0 {
			start = maximum
		}
		if stop == 0 {
			stop = maximum
		}
		if start > stop {
			start, stop = stop, start
		}
		if start == 0 || start > maximum {
			return
		}
		if stop > maximum {
			stop = maximum
		}
		raw = append(raw, numRange{start: start, stop: stop})
	}
	switch v := set.(type) {
	case imap.UIDSet:
		raw = make([]numRange, 0, len(v))
		for _, r := range v {
			appendRange(uint32(r.Start), uint32(r.Stop))
		}
	case imap.SeqSet:
		raw = make([]numRange, 0, len(v))
		for _, r := range v {
			appendRange(r.Start, r.Stop)
		}
	default:
		return nil
	}
	if len(raw) <= 1 {
		return raw
	}
	sort.Slice(raw, func(i, j int) bool {
		if raw[i].start != raw[j].start {
			return raw[i].start < raw[j].start
		}
		return raw[i].stop < raw[j].stop
	})
	merged := raw[:1]
	for _, r := range raw[1:] {
		last := &merged[len(merged)-1]
		if r.start <= last.stop || (last.stop < ^uint32(0) && r.start == last.stop+1) {
			if r.stop > last.stop {
				last.stop = r.stop
			}
		} else {
			merged = append(merged, r)
		}
	}
	return merged
}

func sortedRangesContain(ranges []numRange, number uint32) bool {
	if len(ranges) == 0 || number == 0 {
		return false
	}
	idx := sort.Search(len(ranges), func(i int) bool { return ranges[i].stop >= number })
	return idx < len(ranges) && ranges[idx].start <= number
}

// Resolve a numeric set against the selected mailbox using merged ranges and
// two-pointer intersection: O(N + R) after sorting/merging ranges.
func (s *Session) messageIndexes(set imap.NumSet) []int {
	if len(s.messages) == 0 {
		return nil
	}
	if len(s.uids) != len(s.messages) {
		s.setMessages(s.messages)
	}
	switch v := set.(type) {
	case imap.UIDSet:
		ranges := normalizeNumRanges(v, s.uids[len(s.uids)-1])
		return intersectUIDRanges(s.uids, ranges)
	case imap.SeqSet:
		ranges := normalizeNumRanges(v, uint32(len(s.messages)))
		return intersectSeqRanges(len(s.messages), ranges)
	default:
		return nil
	}
}

func intersectUIDRanges(uids []uint32, ranges []numRange) []int {
	if len(uids) == 0 || len(ranges) == 0 {
		return nil
	}
	var result []int
	i := sort.Search(len(uids), func(idx int) bool { return uids[idx] >= ranges[0].start })
	j := 0
	for i < len(uids) && j < len(ranges) {
		uid := uids[i]
		r := ranges[j]
		if uid < r.start {
			i++
		} else if uid > r.stop {
			j++
		} else {
			result = append(result, i)
			i++
		}
	}
	return result
}

func intersectSeqRanges(total int, ranges []numRange) []int {
	if total == 0 || len(ranges) == 0 {
		return nil
	}
	var result []int
	for _, r := range ranges {
		first := int(r.start) - 1
		if first < 0 {
			first = 0
		}
		last := int(r.stop)
		if last > total {
			last = total
		}
		for i := first; i < last; i++ {
			result = append(result, i)
		}
	}
	return result
}

func intersectIndexesWithRanges(indexes []int, valueAt func(int) uint32, ranges []numRange) []int {
	if len(indexes) == 0 || len(ranges) == 0 {
		return nil
	}
	out := make([]int, 0, len(indexes))
	i, j := 0, 0
	for i < len(indexes) && j < len(ranges) {
		v := valueAt(indexes[i])
		r := ranges[j]
		if v < r.start {
			i++
		} else if v > r.stop {
			j++
		} else {
			out = append(out, indexes[i])
			i++
		}
	}
	return out
}

// searchCandidateIndexes intersects all top-level UID and SeqNum criteria sets
// with the selected mailbox in O(N + R) using sorted merged intervals and two pointers.
func (s *Session) searchCandidateIndexes(criteria *imap.SearchCriteria) []int {
	if len(s.messages) == 0 {
		return nil
	}
	if len(s.uids) != len(s.messages) {
		s.setMessages(s.messages)
	}
	maxSeq := uint32(len(s.messages))
	maxUID := s.uids[len(s.uids)-1]
	if criteria == nil || (len(criteria.UID) == 0 && len(criteria.SeqNum) == 0) {
		all := make([]int, len(s.messages))
		for i := range all {
			all[i] = i
		}
		return all
	}
	var indexes []int
	initialized := false
	for _, set := range criteria.UID {
		ranges := normalizeNumRanges(set, maxUID)
		if !initialized {
			indexes = intersectUIDRanges(s.uids, ranges)
			initialized = true
		} else {
			indexes = intersectIndexesWithRanges(indexes, func(idx int) uint32 { return s.uids[idx] }, ranges)
		}
		if len(indexes) == 0 {
			return nil
		}
	}
	for _, set := range criteria.SeqNum {
		ranges := normalizeNumRanges(set, maxSeq)
		if !initialized {
			indexes = intersectSeqRanges(len(s.messages), ranges)
			initialized = true
		} else {
			indexes = intersectIndexesWithRanges(indexes, func(idx int) uint32 { return uint32(idx + 1) }, ranges)
		}
		if len(indexes) == 0 {
			return nil
		}
	}
	return indexes
}

type compiledSearchCriteria struct {
	seqRanges map[*imap.SearchCriteria][][]numRange
	uidRanges map[*imap.SearchCriteria][][]numRange
}

func (s *Session) compileSearchCriteria(criteria *imap.SearchCriteria) *compiledSearchCriteria {
	if criteria == nil || len(s.messages) == 0 {
		return nil
	}
	if len(s.uids) != len(s.messages) {
		s.setMessages(s.messages)
	}
	compiled := &compiledSearchCriteria{}
	maxSeq := uint32(len(s.messages))
	maxUID := s.uids[len(s.uids)-1]
	var walk func(c *imap.SearchCriteria)
	walk = func(c *imap.SearchCriteria) {
		if c == nil {
			return
		}
		if len(c.SeqNum) > 0 {
			if compiled.seqRanges == nil {
				compiled.seqRanges = make(map[*imap.SearchCriteria][][]numRange)
			}
			sets := make([][]numRange, len(c.SeqNum))
			for i, set := range c.SeqNum {
				sets[i] = normalizeNumRanges(set, maxSeq)
			}
			compiled.seqRanges[c] = sets
		}
		if len(c.UID) > 0 {
			if compiled.uidRanges == nil {
				compiled.uidRanges = make(map[*imap.SearchCriteria][][]numRange)
			}
			sets := make([][]numRange, len(c.UID))
			for i, set := range c.UID {
				sets[i] = normalizeNumRanges(set, maxUID)
			}
			compiled.uidRanges[c] = sets
		}
		for i := range c.Not {
			walk(&c.Not[i])
		}
		for i := range c.Or {
			walk(&c.Or[i][0])
			walk(&c.Or[i][1])
		}
	}
	walk(criteria)
	return compiled
}

func numericRangeContains(set imap.NumSet, number, maximum uint32) bool {
	if maximum == 0 || number == 0 || number > maximum {
		return false
	}
	return sortedRangesContain(normalizeNumRanges(set, maximum), number)
}
