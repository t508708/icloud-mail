package httpserver

func (s *Server) invalidateNativeHMEAvailability() {
	if service, ok := s.hmeSyncSnapshot().(interface{ InvalidateNativeHMEAvailability(int64) }); ok {
		// A storage-sharing change can affect every account in the family.
		service.InvalidateNativeHMEAvailability(0)
	}
}
