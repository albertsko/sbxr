package agent

func (s *Server) addExecSession(id string, cancel func()) bool {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()

	if _, exists := s.execSessions[id]; exists {
		return false
	}

	s.execSessions[id] = cancel

	return true
}

func (s *Server) removeExecSession(id string) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()

	delete(s.execSessions, id)
}

func (s *Server) cancelExecSession(id string) {
	s.sessionsMu.Lock()

	cancel := s.execSessions[id]
	if cancel != nil {
		s.execSessions[id] = nil
	}
	s.sessionsMu.Unlock()

	if cancel != nil {
		cancel()
	}
}

func (s *Server) finishExecSession(id string) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()

	if _, exists := s.execSessions[id]; exists {
		s.execSessions[id] = nil
	}
}
