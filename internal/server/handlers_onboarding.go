package server

import (
	"net/http"
	"strings"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/onboarding"
)

// handleOnboarding отдаёт шаги обучающего тура. Шаги, привязанные к сервису,
// подставляются под первый сервис, которым управляет пользователь (чтобы тур
// работал и для team-trading, а не только для seed-сервиса billing-api).
func (s *Server) handleOnboarding(w http.ResponseWriter, r *http.Request, user domain.User, ms []domain.Membership) {
	steps := onboarding.Steps()
	if services, err := s.store.ListServices(); err == nil {
		for _, svc := range services {
			if !s.policy.AccessFor(user, ms, svc).CanManage {
				continue
			}
			for i := range steps {
				steps[i].Route = strings.ReplaceAll(steps[i].Route, "s-billing-api", svc.ID)
				steps[i].Target = strings.ReplaceAll(steps[i].Target, "s-billing-api", svc.ID)
			}
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"steps": steps})
}
