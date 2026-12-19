// Package domain содержит доменные типы демо-платформы Gamma-IaaS.
package domain

import "time"

// Role — роль участника группы.
type Role string

const (
	RoleOwner  Role = "owner"
	RoleMember Role = "member"
)

// Group — группа пользователей (команда), владелец сервисов и квот.
type Group struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Slug      string    `json:"slug"`
	CreatedAt time.Time `json:"created_at"`
}

// User — учётная запись демо-пользователя.
type User struct {
	ID           string `json:"id"`
	Login        string `json:"login"`
	Name         string `json:"name"`
	PasswordHash string `json:"-"`
	IsAdmin      bool   `json:"is_admin"`
}

// Membership — принадлежность пользователя к группе.
type Membership struct {
	UserID  string `json:"user_id"`
	GroupID string `json:"group_id"`
	Role    Role   `json:"role"`
}

// ServiceStatus — статус сервиса.
type ServiceStatus string

const (
	ServiceActive  ServiceStatus = "active"
	ServicePending ServiceStatus = "pending"
	ServiceError   ServiceStatus = "error"
)

// SettingType — тип значения настройки etcd.
type SettingType string

const (
	SettingString   SettingType = "string"
	SettingInt      SettingType = "int"
	SettingFloat    SettingType = "float"
	SettingBool     SettingType = "bool"
	SettingJSON     SettingType = "json"
	SettingDuration SettingType = "duration"
	SettingSize     SettingType = "size"
)

// SettingSchema описывает один ключ типизированных настроек сервиса.
type SettingSchema struct {
	Key         string      `json:"key"`
	Type        SettingType `json:"type"`
	Default     string      `json:"default"`
	Description string      `json:"description"`
	Validation  string      `json:"validation,omitempty"`
}

// Service — карточка сервиса.
type Service struct {
	ID             string          `json:"id"`
	GroupID        string          `json:"group_id"`
	Name           string          `json:"name"`
	Slug           string          `json:"slug"`
	Description    string          `json:"description"`
	RepoURL        string          `json:"repo_url"`
	DocsURL        string          `json:"docs_url"`
	GrafanaURL     string          `json:"grafana_url"`
	EtcdPrefix     string          `json:"etcd_prefix"`
	Status         ServiceStatus   `json:"status"`
	ProtoFiles     []string        `json:"proto_files"`
	SettingsSchema []SettingSchema `json:"settings_schema"`
	CreatedAt      time.Time       `json:"created_at"`
}

// ResourceType — тип заказываемого ресурса.
type ResourceType string

const (
	ResourceCPU       ResourceType = "cpu"
	ResourceRAM       ResourceType = "ram"
	ResourcePostgres  ResourceType = "postgres_db"
	ResourceKafka     ResourceType = "kafka_topic"
	ResourceRedis     ResourceType = "redis"
	ResourceMemcached ResourceType = "memcached"
)

// Resource — заказанный сервисом ресурс.
type Resource struct {
	ID        string         `json:"id"`
	ServiceID string         `json:"service_id"`
	GroupID   string         `json:"group_id"`
	Type      ResourceType   `json:"type"`
	Name      string         `json:"name"`
	Params    map[string]any `json:"params,omitempty"`
	Status    string         `json:"status"`
	CreatedAt time.Time      `json:"created_at"`
}

// Quota — лимит группы по типу ресурса.
type Quota struct {
	GroupID      string       `json:"group_id"`
	ResourceType ResourceType `json:"resource_type"`
	Limit        int          `json:"limit"`
}

// OperationStatus — состояние асинхронной операции провижининга.
type OperationStatus string

const (
	OpPending      OperationStatus = "pending"
	OpProvisioning OperationStatus = "provisioning"
	OpActive       OperationStatus = "active"
	OpError        OperationStatus = "error"
	OpDeleting     OperationStatus = "deleting"
	OpDeleted      OperationStatus = "deleted"
)

// StepStatus — состояние шага операции.
type StepStatus string

const (
	StepPending StepStatus = "pending"
	StepRunning StepStatus = "running"
	StepDone    StepStatus = "done"
	StepError   StepStatus = "error"
)

// OperationStep — один шаг провижининга.
type OperationStep struct {
	Name       string     `json:"name"`
	Status     StepStatus `json:"status"`
	Message    string     `json:"message,omitempty"`
	StartedAt  time.Time  `json:"started_at,omitempty"`
	FinishedAt time.Time  `json:"finished_at,omitempty"`
}

// Operation — долгая операция провижининга (workflow).
type Operation struct {
	ID             string          `json:"id"`
	IdempotencyKey string          `json:"idempotency_key"`
	GroupID        string          `json:"group_id"`
	ServiceID      string          `json:"service_id"`
	Type           string          `json:"type"`
	Status         OperationStatus `json:"status"`
	Steps          []OperationStep `json:"steps"`
	// Params — параметры исходного запроса провижининга (например, создаваемый
	// сервис и список ресурсов). Хранятся в операции, чтобы шаги могли
	// возобновляться после рестарта (retry/reconciliation).
	Params    map[string]any `json:"params,omitempty"`
	Error     string         `json:"error,omitempty"`
	Result    map[string]any `json:"result,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// Pod — мок k8s-пода.
type Pod struct {
	ID        string    `json:"id"`
	ServiceID string    `json:"service_id"`
	Name      string    `json:"name"`
	Namespace string    `json:"namespace"`
	Status    string    `json:"status"`
	Image     string    `json:"image"`
	Restarts  int       `json:"restarts"`
	StartedAt time.Time `json:"started_at"`
}

// PodLog — строка лога пода.
type PodLog struct {
	ID      string    `json:"id"`
	PodID   string    `json:"pod_id"`
	TS      time.Time `json:"ts"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
	Source  string    `json:"source"`
}

// VM — мок виртуальной машины (VX-провайдер).
type VM struct {
	ID          string    `json:"id"`
	ServiceID   string    `json:"service_id"`
	OperationID string    `json:"operation_id"`
	Name        string    `json:"name"`
	IP          string    `json:"ip"`
	CPU         int       `json:"cpu"`
	RAM         int       `json:"ram"`
	Provider    string    `json:"provider"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
}

// NetBoxPool — мок IP-пула NetBox.
type NetBoxPool struct {
	ID          string `json:"id"`
	CIDR        string `json:"cidr"`
	Description string `json:"description"`
}

// NetBoxAllocation — выданный из пула IP.
type NetBoxAllocation struct {
	ID          string    `json:"id"`
	PoolID      string    `json:"pool_id"`
	IP          string    `json:"ip"`
	ServiceID   string    `json:"service_id"`
	OperationID string    `json:"operation_id"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
}

// Deploy — мок деплоя из GitLab-репозитория.
type Deploy struct {
	ID        string    `json:"id"`
	ServiceID string    `json:"service_id"`
	RepoURL   string    `json:"repo_url"`
	Branch    string    `json:"branch"`
	CommitSHA string    `json:"commit_sha"`
	Status    string    `json:"status"`
	Log       string    `json:"log"`
	CreatedAt time.Time `json:"created_at"`
}

// AuditLog — запись аудита.
type AuditLog struct {
	ID      string    `json:"id"`
	TS      time.Time `json:"ts"`
	UserID  string    `json:"user_id"`
	GroupID string    `json:"group_id"`
	Action  string    `json:"action"`
	Target  string    `json:"target"`
	Detail  string    `json:"detail"`
}

// SeedData — начальные демо-данные.
type SeedData struct {
	Groups      []Group
	Users       []User
	Memberships []Membership
	Services    []Service
	Quotas      []Quota
	Resources   []Resource
	Pods        []Pod
	PodLogs     []PodLog
	NetBoxPools []NetBoxPool
	Operations  []Operation
	VMs         []VM
	Deploys     []Deploy
	AuditLogs   []AuditLog
}
