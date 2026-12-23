package publicimap

import (
	"sort"

	imap "github.com/emersion/go-imap/v2"
	"icloud-api/internal/domain"
)

func (s *Session) setMessages(messages []domain.ArchivedMailboxMessage) {
	sort.Slice(messages, func(i, j int) bool { return messages[i].MailboxUID < messages[j].MailboxUID })
	s.messages = messages
	s.uids = make([]uint32, len(messages))
	for i := range messages {
		s.uids[i] = messages[i].MailboxUID
	}
}

// Resolve each numeric range with two searches, then merge overlapping ranges
// so a message is emitted once even when ranges overlap.
func (s *Session) messageIndexes(set imap.NumSet) []int {
	if len(s.messages) == 0 {
		return nil
	}
	if len(s.uids) != len(s.messages) {
		s.setMessages(s.messages)
	}
	type interval struct{ first, end int }
	var intervals []interval
	add := func(start, stop, maximum uint32, uid bool) {
		if start == 0 {
			start = maximum
		}
		if stop == 0 {
			stop = maximum
		}
		if start > stop {
			start, stop = stop, start
		}
		first, end := 0, 0
		if uid {
			first = sort.Search(len(s.uids), func(i int) bool { return s.uids[i] >= start })
			end = sort.Search(len(s.uids), func(i int) bool { return s.uids[i] > stop })
		} else {
			first, end = int(min(max(start, 1)-1, uint32(len(s.messages)))), int(min(stop, uint32(len(s.messages))))
		}
		if first < end {
			intervals = append(intervals, interval{first, end})
		}
	}
	switch v := set.(type) {
	case imap.UIDSet:
		for _, r := range v {
			add(uint32(r.Start), uint32(r.Stop), s.uids[len(s.uids)-1], true)
		}
	case imap.SeqSet:
		for _, r := range v {
			add(r.Start, r.Stop, uint32(len(s.messages)), false)
		}
	}
	sort.Slice(intervals, func(i, j int) bool { return intervals[i].first < intervals[j].first })
	var result []int
	last := -1
	for _, r := range intervals {
		for i := max(r.first, last+1); i < r.end; i++ {
			result = append(result, i)
			last = i
		}
	}
	return result
}

func numericRangeContains(set imap.NumSet, number, maximum uint32) bool {
	contains := func(start, stop uint32) bool {
		if start == 0 {
			start = maximum
		}
		if stop == 0 {
			stop = maximum
		}
		if start > stop {
			start, stop = stop, start
		}
		return start > 0 && start <= number && number <= stop
	}
	switch v := set.(type) {
	case imap.UIDSet:
		for _, r := range v {
			if contains(uint32(r.Start), uint32(r.Stop)) {
				return true
			}
		}
	case imap.SeqSet:
		for _, r := range v {
			if contains(r.Start, r.Stop) {
				return true
			}
		}
	}
	return false
}
