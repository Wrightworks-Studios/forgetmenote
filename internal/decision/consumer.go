package decision

import "github.com/Wrightworks-Studios/forgetmenote-core/decide"

// ValidateRequest lets concrete consumers form complete, bounded batches before
// reserving paid work. It does not read credentials or make a request.
func (s *Service) ValidateRequest(request decide.Request) error {
	if s == nil {
		return ErrDisabled
	}
	_, _, err := s.provider.prepare(request)
	return err
}
func (s *Service) Model() string {
	if s == nil {
		return ""
	}
	return s.config.Model
}

func (s *Service) QuestionLimit() int {
	if s == nil {
		return 0
	}
	return s.config.Limits.Questions
}

func (s *Service) Concurrency() int {
	if s == nil {
		return 0
	}
	return s.config.Limits.Concurrent
}
