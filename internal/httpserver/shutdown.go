package httpserver

// BeginShutdown releases long-lived event streams before HTTP request draining.
func (s *Server) BeginShutdown() {
	s.shutdownOnce.Do(func() {
		if s.shutdown != nil {
			close(s.shutdown)
		}
	})
}
