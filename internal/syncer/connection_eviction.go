package syncer

func (m *Manager) evictMailConnection(accountID int64) {
	if evictor, ok := m.fetcher.(interface{ EvictAccountConnection(int64) }); ok {
		evictor.EvictAccountConnection(accountID)
	}
}
