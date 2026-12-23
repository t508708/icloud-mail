package httpserver

import mailfetch "icloud-api/internal/mail"

// MailSyncObserver exposes aggregate counters and immediate account eviction.
type MailSyncObserver interface {
	ConnectionMetrics() mailfetch.ConnectionMetrics
	EvictAccountConnection(int64)
}

// SetMailSyncObserver must be called before the HTTP server starts serving.
func (s *Server) SetMailSyncObserver(observer MailSyncObserver) {
	s.mailSyncObserver = observer
}

func (s *Server) mailSyncMetrics() mailfetch.ConnectionMetrics {
	if s.mailSyncObserver == nil {
		return mailfetch.ConnectionMetrics{}
	}
	return s.mailSyncObserver.ConnectionMetrics()
}
