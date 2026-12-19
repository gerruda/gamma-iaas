// Package store определяет контракт хранилища доменных данных.
package store

import (
	"errors"
	"time"

	"gamma-iaas/internal/domain"
)

var (
	// ErrNotFound — сущность не найдена.
	ErrNotFound = errors.New("not found")
	// ErrConflict — конфликт (например, дубликат idempotency key).
	ErrConflict = errors.New("conflict")
)

// Store — агрегированный контракт хранилища.
// Реализации: memory (тесты/демо) и postgres (prod).
type Store interface {
	// --- Пользователи и группы ---
	GetUserByLogin(login string) (domain.User, error)
	GetUser(id string) (domain.User, error)
	ListUsers() ([]domain.User, error)
	GetGroup(id string) (domain.Group, error)
	ListGroups() ([]domain.Group, error)
	ListMembershipsByUser(userID string) ([]domain.Membership, error)
	ListMembershipsByGroup(groupID string) ([]domain.Membership, error)

	// --- Сервисы ---
	GetService(id string) (domain.Service, error)
	ListServices() ([]domain.Service, error)
	ListServicesByGroup(groupID string) ([]domain.Service, error)
	CreateService(s domain.Service) (domain.Service, error)
	UpdateService(s domain.Service) error
	DeleteService(id string) error

	// --- Квоты ---
	ListQuotas(groupID string) ([]domain.Quota, error)
	GetQuota(groupID string, rt domain.ResourceType) (domain.Quota, error)
	SetQuota(q domain.Quota) error

	// --- Ресурсы ---
	GetResource(id string) (domain.Resource, error)
	ListResourcesByService(serviceID string) ([]domain.Resource, error)
	ListResourcesByGroup(groupID string) ([]domain.Resource, error)
	CreateResource(r domain.Resource) (domain.Resource, error)
	DeleteResource(id string) error
	CountResourcesByGroup(groupID string, rt domain.ResourceType) (int, error)

	// --- Операции (workflow) ---
	GetOperation(id string) (domain.Operation, error)
	GetOperationByIdempotencyKey(key string) (domain.Operation, error)
	ListOperationsByGroup(groupID string) ([]domain.Operation, error)
	ListOperationsByService(serviceID string) ([]domain.Operation, error)
	ListOperationsByStatus(status domain.OperationStatus) ([]domain.Operation, error)
	CreateOperation(op domain.Operation) (domain.Operation, error)
	UpdateOperation(op domain.Operation) error

	// --- Поды и логи (мок k8s) ---
	ListPodsByService(serviceID string) ([]domain.Pod, error)
	GetPod(id string) (domain.Pod, error)
	ListPodLogs(podID, level string, since time.Time) ([]domain.PodLog, error)

	// --- Моки инфраструктуры ---
	ListNetBoxPools() ([]domain.NetBoxPool, error)
	ListNetBoxAllocations() ([]domain.NetBoxAllocation, error)
	AllocateIP(poolID, serviceID, operationID string) (domain.NetBoxAllocation, error)
	ReleaseIPsByService(serviceID string) error
	ListVMsByService(serviceID string) ([]domain.VM, error)
	CreateVM(vm domain.VM) (domain.VM, error)
	UpdateVM(vm domain.VM) error
	DeleteVM(id string) error
	ListDeploysByService(serviceID string) ([]domain.Deploy, error)
	CreateDeploy(d domain.Deploy) (domain.Deploy, error)

	// --- Аудит ---
	AppendAudit(a domain.AuditLog) error
	ListAudit(groupID string) ([]domain.AuditLog, error)

	// --- Жизненный цикл ---
	Seed(data domain.SeedData) error
	Close() error
}
