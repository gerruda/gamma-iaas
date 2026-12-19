package auth

import "gamma-iaas/internal/domain"

// Access описывает права пользователя на конкретный сервис.
type Access struct {
	// CanViewBasic — видеть базовую карточку (название, описание, статус,
	// ссылки, proto-контракт). Доступна всем авторизованным.
	CanViewBasic bool
	// CanViewFull — видеть полную карточку (ресурсы, etcd, поды, логи).
	CanViewFull bool
	// CanManage — управлять: etcd, ресурсы, логи, заказ, удаление.
	CanManage bool
}

// Policy вычисляет права доступа. Реализация stateless и тестируемая.
type Policy struct{}

// AccessFor вычисляет права пользователя на сервис.
//   - администратор: полный доступ ко всем сервисам;
//   - участник группы-владельца: полный доступ (свои сервисы);
//   - иначе: только базовая карточка (чужие сервисы, read-only).
func (Policy) AccessFor(user domain.User, memberships []domain.Membership, svc domain.Service) Access {
	if user.IsAdmin {
		return Access{CanViewBasic: true, CanViewFull: true, CanManage: true}
	}
	for _, m := range memberships {
		if m.GroupID == svc.GroupID {
			return Access{CanViewBasic: true, CanViewFull: true, CanManage: true}
		}
	}
	return Access{CanViewBasic: true, CanViewFull: false, CanManage: false}
}

// IsMember проверяет, состоит ли пользователь в группе.
func IsMember(memberships []domain.Membership, groupID string) bool {
	for _, m := range memberships {
		if m.GroupID == groupID {
			return true
		}
	}
	return false
}

// IsOwner проверяет, является ли пользователь владельцем группы.
func IsOwner(memberships []domain.Membership, groupID string) bool {
	for _, m := range memberships {
		if m.GroupID == groupID && m.Role == domain.RoleOwner {
			return true
		}
	}
	return false
}
