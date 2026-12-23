package applefamily

const retainedChallengeLimit = 1024

// The caller holds challengeMu while reserving a parked authentication flow.
func (s *Service) challengeCapacityLocked() bool {
	return len(s.challenges)+len(s.storeChallenges)+len(s.addChallenges)+len(s.forwardFlows) < retainedChallengeLimit
}
