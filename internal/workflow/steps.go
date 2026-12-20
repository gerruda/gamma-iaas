package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/store"
)

// decodeRequest извлекает Request из Operation.Params["request"].
// Отсутствие/некорректность параметров — понятная ошибка (например, для
// seeded-операций, созданных в обход движка).
func decodeRequest(op domain.Operation) (Request, error) {
	raw, ok := op.Params["request"]
	if !ok || raw == nil {
		return Request{}, errors.New("в операции нет параметров запроса Params[\"request\"] (операция создана без workflow-параметров)")
	}
	s, ok := raw.(string)
	if !ok {
		return Request{}, fmt.Errorf("Params[\"request\"] имеет тип %T, ожидается JSON-строка", raw)
	}
	var req Request
	if err := json.Unmarshal([]byte(s), &req); err != nil {
		return Request{}, fmt.Errorf("декодирование Params[\"request\"]: %w", err)
	}
	// Страховка: пустые идентификаторы берём из самой операции.
	if req.Type == "" {
		req.Type = op.Type
	}
	if req.GroupID == "" {
		req.GroupID = op.GroupID
	}
	if req.ServiceID == "" {
		req.ServiceID = op.ServiceID
	}
	if req.Type == TypeCreateService && req.Service == nil {
		return Request{}, errors.New("в запросе create_service отсутствует Service")
	}
	// Повторная проверка allowlist типов при возобновлении (Run/Retry): старые
	// или подменённые Params не должны протаскивать неизвестные типы ресурсов.
	for i, spec := range req.Resources {
		if spec.Type == "" || !isKnownResourceType(spec.Type) {
			return Request{}, fmt.Errorf("workflow: ресурс #%d: неизвестный тип %q", i+1, spec.Type)
		}
	}
	return req, nil
}

// execStep выполняет шаг операции по имени.
// Все шаги идемпотентны: повторный вызов не создаёт дублей и переиспользует
// уже созданные артефакты (это основа resume/Retry).
func (e *Engine) execStep(ctx context.Context, op *domain.Operation, req *Request, name string) (string, error) {
	switch name {
	case "create_service":
		return e.stepCreateService(op, req)
	case "check_quota":
		return e.stepCheckQuota(op, req)
	case "netbox_allocate_ip":
		return e.stepAllocateIP(op)
	case "create_vm":
		return e.stepCreateVM(op, req)
	case "ansible_bootstrap":
		return e.stepAnsible(ctx, op, req)
	case "gitlab_deploy":
		return e.stepDeploy(op, req)
	case "provision_resources":
		return e.stepProvisionResources(op, req)
	case "finalize":
		return e.stepFinalize(op, req)
	default:
		return "", fmt.Errorf("неизвестный шаг %q", name)
	}
}

// stepCreateService создаёт сервис в статусе pending, если его ещё нет.
func (e *Engine) stepCreateService(op *domain.Operation, req *Request) (string, error) {
	if req.Service == nil {
		return "", errors.New("create_service: в запросе отсутствует Service")
	}
	svc := *req.Service
	if svc.ID == "" {
		svc.ID = op.ServiceID
	}
	if svc.ID == "" {
		return "", errors.New("create_service: не задан ID сервиса")
	}
	if existing, err := e.store.GetService(svc.ID); err == nil {
		return fmt.Sprintf("сервис %s уже существует (идемпотентно, status=%s)", existing.Slug, existing.Status), nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", fmt.Errorf("create_service: проверка сервиса %s: %w", svc.ID, err)
	}
	svc.Status = domain.ServicePending
	if svc.CreatedAt.IsZero() {
		svc.CreatedAt = e.now()
	}
	if svc.EtcdPrefix == "" && svc.Slug != "" {
		svc.EtcdPrefix = "/gamma/services/" + svc.Slug + "/config/"
	}
	created, err := e.store.CreateService(svc)
	if errors.Is(err, store.ErrConflict) {
		// Гонка/повтор: сервис уже создан.
		if existing, gerr := e.store.GetService(svc.ID); gerr == nil {
			return fmt.Sprintf("сервис %s уже существует (идемпотентно, status=%s)", existing.Slug, existing.Status), nil
		}
	}
	if err != nil {
		return "", fmt.Errorf("create_service: создание сервиса %s: %w", svc.ID, err)
	}
	return fmt.Sprintf("сервис %s создан (ID %s, status pending)", created.Slug, created.ID), nil
}

// stepCheckQuota проверяет квоты группы для запрошенных ресурсов.
//
// Считаются только реально новые ресурсы: если ресурс с тем же
// (ServiceID, Type, Name) уже существует, provision_resources его не создаёт,
// поэтому в квоту он не включается (это же обеспечивает идемпотентность Retry).
// Для типа ресурса без квоты (GetQuota → ErrNotFound) лимит не применяется.
func (e *Engine) stepCheckQuota(op *domain.Operation, req *Request) (string, error) {
	if len(req.Resources) == 0 {
		return "ресурсы не запрошены — квоты не требуются", nil
	}
	existing, err := e.store.ListResourcesByService(op.ServiceID)
	if err != nil {
		return "", fmt.Errorf("check_quota: ресурсы сервиса: %w", err)
	}
	present := make(map[string]bool, len(existing))
	for _, r := range existing {
		present[resourceKey(r.Type, r.Name)] = true
	}
	// Запрашиваемые новые ресурсы в порядке первого появления типа.
	var order []domain.ResourceType
	requested := map[domain.ResourceType]int{}
	for _, spec := range req.Resources {
		if present[resourceKey(spec.Type, spec.Name)] {
			continue // уже существует — не создаётся и не тратит квоту
		}
		if _, seen := requested[spec.Type]; !seen {
			order = append(order, spec.Type)
		}
		requested[spec.Type]++
	}
	if len(order) == 0 {
		return "квоты в норме (новых ресурсов нет)", nil
	}
	checked := make([]string, 0, len(order))
	for _, rt := range order {
		n := requested[rt]
		used, err := e.store.CountResourcesByGroup(op.GroupID, rt)
		if err != nil {
			return "", fmt.Errorf("check_quota: подсчёт ресурсов %s: %w", rt, err)
		}
		quota, err := e.store.GetQuota(op.GroupID, rt)
		if errors.Is(err, store.ErrNotFound) {
			// Квоты на этот тип нет — без лимита.
			checked = append(checked, fmt.Sprintf("%s: нет квоты (без лимита), запрошено %d", rt, n))
			continue
		}
		if err != nil {
			return "", fmt.Errorf("check_quota: квота %s: %w", rt, err)
		}
		if used+n > quota.Limit {
			return "", fmt.Errorf("превышение квоты %s: использовано %d, запрошено %d, лимит %d", rt, used, n, quota.Limit)
		}
		checked = append(checked, fmt.Sprintf("%s: %d+%d <= %d", rt, used, n, quota.Limit))
	}
	return "квоты в норме: " + strings.Join(checked, "; "), nil
}

// stepAllocateIP выделяет IP из первого пула NetBox; идемпотентно по (сервис, операция).
func (e *Engine) stepAllocateIP(op *domain.Operation) (string, error) {
	pools, err := e.store.ListNetBoxPools()
	if err != nil {
		return "", fmt.Errorf("netbox_allocate_ip: пулы: %w", err)
	}
	if len(pools) == 0 {
		return "", errors.New("netbox_allocate_ip: нет доступных пулов NetBox")
	}
	pool := pools[0] // первый пул; ListNetBoxPools сортирует по ID
	alloc, err := e.store.AllocateIP(pool.ID, op.ServiceID, op.ID)
	if err != nil {
		return "", fmt.Errorf("netbox_allocate_ip: пул %s: %w", pool.ID, err)
	}
	op.Result["alloc_id"] = alloc.ID
	op.Result["ip"] = alloc.IP
	return fmt.Sprintf("выделен IP %s (аллокация %s, пул %s)", alloc.IP, alloc.ID, pool.ID), nil
}

// stepCreateVM создаёт VM операции (или переиспользует уже созданную этой операцией).
// cpu/ram берутся из параметров ресурсов cpu/ram (cores / gb), по умолчанию 2/4.
func (e *Engine) stepCreateVM(op *domain.Operation, req *Request) (string, error) {
	// Идемпотентность: VM этой операции уже есть — переиспользуем.
	if vm, ok, err := e.findVMByOperation(op.ServiceID, op.ID); err != nil {
		return "", fmt.Errorf("create_vm: список VM: %w", err)
	} else if ok {
		op.Result["vm_id"] = vm.ID
		op.Result["ip"] = vm.IP
		op.Result["address"] = vm.IP
		return fmt.Sprintf("VM %s уже создана (идемпотентно, IP %s)", vm.Name, vm.IP), nil
	}
	ip := resultString(op.Result, "ip")
	if ip == "" {
		return "", errors.New("create_vm: IP не выделен (шаг netbox_allocate_ip не выполнен)")
	}
	slug := ""
	if req.Service != nil {
		slug = req.Service.Slug
	}
	if slug == "" {
		if svc, err := e.store.GetService(op.ServiceID); err == nil {
			slug = svc.Slug
		}
	}
	if slug == "" {
		slug = op.ServiceID
	}
	cpu, ram := vmSpecFromRequest(req)
	vm, err := e.store.CreateVM(domain.VM{
		ServiceID:   op.ServiceID,
		OperationID: op.ID,
		Name:        slug + "-vm",
		IP:          ip,
		CPU:         cpu,
		RAM:         ram,
		Provider:    vmProvider,
		Status:      "running",
		CreatedAt:   e.now(),
	})
	if errors.Is(err, store.ErrConflict) {
		// Гонка/повтор: перечитываем VM операции.
		if existing, ok, lerr := e.findVMByOperation(op.ServiceID, op.ID); lerr == nil && ok {
			op.Result["vm_id"] = existing.ID
			op.Result["ip"] = existing.IP
			op.Result["address"] = existing.IP
			return fmt.Sprintf("VM %s уже создана (идемпотентно, IP %s)", existing.Name, existing.IP), nil
		}
	}
	if err != nil {
		return "", fmt.Errorf("create_vm: создание VM: %w", err)
	}
	op.Result["vm_id"] = vm.ID
	op.Result["ip"] = vm.IP
	op.Result["address"] = vm.IP
	return fmt.Sprintf("VM %s создана (%d vCPU / %d GiB, IP %s, провайдер %s)", vm.Name, vm.CPU, vm.RAM, vm.IP, vm.Provider), nil
}

// stepAnsible запускает bootstrap-playbook через AnsibleRunner.
// Если AnsibleRunner не сконфигурирован (Ansible == nil) — встроенная имитация
// успеха (memory-режим демо).
func (e *Engine) stepAnsible(ctx context.Context, op *domain.Operation, req *Request) (string, error) {
	ip := resultString(op.Result, "ip")
	if ip == "" {
		return "", errors.New("ansible_bootstrap: IP не выделен (шаг netbox_allocate_ip не выполнен)")
	}
	slug := ""
	if req.Service != nil {
		slug = req.Service.Slug
	}
	if slug == "" {
		if svc, err := e.store.GetService(op.ServiceID); err == nil {
			slug = svc.Slug
		}
	}
	if slug == "" {
		slug = op.ServiceID
	}
	cpu, ram := vmSpecFromRequest(req)
	if vmID := resultString(op.Result, "vm_id"); vmID != "" {
		if vms, err := e.store.ListVMsByService(op.ServiceID); err == nil {
			for _, vm := range vms {
				if vm.ID == vmID {
					cpu, ram = vm.CPU, vm.RAM
				}
			}
		}
	}
	if e.ansible == nil {
		// memory-режим: ansible не сконфигурирован — имитация успешного прогона.
		return fmt.Sprintf("memory-режим: ansible-playbook %s выполнен для %s (IP %s, %d vCPU / %d GiB, operation %s)",
			DefaultPlaybook, slug, ip, cpu, ram, op.ID), nil
	}
	// «ip» — по контракту workflow; «service_ip» — имя переменной, которое
	// использует ansible/bootstrap.yml (передаём оба, чтобы playbook видел адрес).
	vars := map[string]string{
		"service":      slug,
		"ip":           ip,
		"service_ip":   ip,
		"cpu":          strconv.Itoa(cpu),
		"ram":          strconv.Itoa(ram),
		"operation_id": op.ID,
	}
	out, err := e.ansible.Run(ctx, DefaultPlaybook, vars)
	if err != nil {
		return "", fmt.Errorf("ansible_bootstrap: playbook %s: %w", DefaultPlaybook, err)
	}
	if strings.TrimSpace(out) == "" {
		out = fmt.Sprintf("ansible-playbook %s выполнен", DefaultPlaybook)
	}
	return out, nil
}

// stepDeploy создаёт мок-деплой из GitLab (идемпотентно: deploy_id в Result).
func (e *Engine) stepDeploy(op *domain.Operation, req *Request) (string, error) {
	if depID := resultString(op.Result, "deploy_id"); depID != "" {
		return fmt.Sprintf("деплой %s уже создан (идемпотентно)", depID), nil
	}
	svc, err := e.store.GetService(op.ServiceID)
	if err != nil && req.Service != nil {
		svc = *req.Service
		svc.ID = op.ServiceID
		err = nil
	}
	if err != nil {
		return "", fmt.Errorf("gitlab_deploy: сервис %s: %w", op.ServiceID, err)
	}
	slug := svc.Slug
	if slug == "" {
		slug = op.ServiceID
	}
	repoURL := svc.RepoURL
	if repoURL == "" {
		repoURL = "https://gitlab.gamma.local/demo/" + slug + ".git"
	}
	commit := fakeCommitSHA(op.ID, slug, len(req.Resources))
	log := fmt.Sprintf("Cloning repository %s...\nBuilding image %s:demo...\nPushing to registry.gamma.local/demo/%s:demo...\nRolling update deployment %s...\nDeployment successful (mock, operation %s)",
		repoURL, slug, slug, slug, op.ID)
	dep, err := e.store.CreateDeploy(domain.Deploy{
		ServiceID: op.ServiceID,
		RepoURL:   repoURL,
		Branch:    "main",
		CommitSHA: commit,
		Status:    "success",
		Log:       log,
		CreatedAt: e.now(),
	})
	if err != nil {
		return "", fmt.Errorf("gitlab_deploy: создание деплоя: %w", err)
	}
	op.Result["deploy_id"] = dep.ID
	return fmt.Sprintf("деплой %s выполнен: %s (commit %s)", dep.ID, repoURL, commit[:8]), nil
}

// stepProvisionResources создаёт ресурсы из запроса (идемпотентно по
// (ServiceID, Type, Name)). В Result["resource_ids"] попадают только ресурсы,
// созданные ЭТОЙ операцией: существовавшие ранее не дублируются и не
// присваиваются, поэтому компенсация их не тронет.
func (e *Engine) stepProvisionResources(op *domain.Operation, req *Request) (string, error) {
	existing, err := e.store.ListResourcesByService(op.ServiceID)
	if err != nil {
		return "", fmt.Errorf("provision_resources: ресурсы сервиса: %w", err)
	}
	index := make(map[string]domain.Resource, len(existing))
	for _, r := range existing {
		index[resourceKey(r.Type, r.Name)] = r
	}
	// ID, уже созданные этой операцией ранее (возобновление после сбоя).
	ids := resultStrings(op.Result, "resource_ids")
	created, skipped := 0, 0
	for _, spec := range req.Resources {
		key := resourceKey(spec.Type, spec.Name)
		if _, ok := index[key]; ok {
			// Ресурс уже существует: не дублируем. В resource_ids он попадает,
			// только если был создан этой операцией (тогда он уже в ids).
			skipped++
			continue
		}
		res, err := e.store.CreateResource(domain.Resource{
			ServiceID: op.ServiceID,
			GroupID:   op.GroupID,
			Type:      spec.Type,
			Name:      spec.Name,
			Params:    spec.Params,
			Status:    "active",
			CreatedAt: e.now(),
		})
		if err != nil {
			return "", fmt.Errorf("provision_resources: создание %s %q: %w", spec.Type, spec.Name, err)
		}
		index[key] = res
		ids = append(ids, res.ID)
		created++
		// Сразу фиксируем ID созданного ресурса: если следующий ресурс упадёт,
		// компенсация должна знать о частично созданном.
		op.Result["resource_ids"] = ids
		if err := e.save(op); err != nil {
			return "", err
		}
	}
	if len(ids) > 0 {
		op.Result["resource_ids"] = ids
	} else {
		delete(op.Result, "resource_ids")
	}
	return fmt.Sprintf("ресурсы готовы: создано %d, уже существовало %d", created, skipped), nil
}

// stepFinalize переводит сервис в active (для create_service), формирует отчёт
// Result (address/endpoints/links/message) и пишет аудит.
func (e *Engine) stepFinalize(op *domain.Operation, req *Request) (string, error) {
	svc, err := e.store.GetService(op.ServiceID)
	if err != nil && req.Service != nil {
		svc = *req.Service
		svc.ID = op.ServiceID
		err = nil
	}
	if err != nil {
		return "", fmt.Errorf("finalize: сервис %s: %w", op.ServiceID, err)
	}
	// IP для отчёта: для create_service — IP этой операции, для add_resource —
	// IP существующей VM сервиса (если есть).
	ip := resultString(op.Result, "ip")
	if ip == "" {
		if vms, verr := e.store.ListVMsByService(op.ServiceID); verr == nil {
			for _, vm := range vms {
				if vm.Status == "running" && vm.IP != "" {
					ip = vm.IP
					break
				}
			}
			if ip == "" && len(vms) > 0 {
				ip = vms[0].IP
			}
		}
	}
	if op.Type == TypeCreateService && svc.Status != domain.ServiceActive {
		svc.Status = domain.ServiceActive
		if err := e.store.UpdateService(svc); err != nil {
			return "", fmt.Errorf("finalize: обновление сервиса %s: %w", op.ServiceID, err)
		}
	}
	slug := svc.Slug
	if slug == "" {
		slug = op.ServiceID
	}
	res := op.Result
	if res == nil {
		res = map[string]any{}
		op.Result = res
	}
	if ip != "" {
		httpURL := "http://" + ip + ":8080"
		grpcURL := "grpc://" + ip + ":50051"
		res["ip"] = ip
		res["address"] = httpURL
		res["endpoints"] = []string{httpURL, grpcURL}
	} else {
		delete(res, "address")
		delete(res, "endpoints")
	}
	links := make([]string, 0, 2)
	if svc.DocsURL != "" {
		links = append(links, svc.DocsURL)
	}
	if svc.GrafanaURL != "" {
		links = append(links, svc.GrafanaURL)
	}
	if len(links) > 0 {
		res["links"] = links
	} else {
		delete(res, "links")
	}
	var message string
	if op.Type == TypeCreateService {
		if ip != "" {
			message = fmt.Sprintf("Виртуалка поднялась, адрес %s, ручки: http://%s:8080, grpc://%s:50051.", ip, ip, ip)
		} else {
			message = "Виртуалка поднялась."
		}
	} else {
		if ip != "" {
			message = fmt.Sprintf("Ресурсы добавлены к сервису %s, адрес %s, ручки: http://%s:8080, grpc://%s:50051.", slug, ip, ip, ip)
		} else {
			message = fmt.Sprintf("Ресурсы добавлены к сервису %s.", slug)
		}
	}
	res["message"] = message
	e.audit(auditUser(req), op.GroupID, "operation.completed", op.ID,
		fmt.Sprintf("Операция %s завершена: %s", op.Type, message))
	return message, nil
}

// compensatedSteps — шаги, чьи артефакты откатывает компенсация: если они были
// done, их нужно выполнить заново при Retry.
func compensatedSteps(opType string) []string {
	if opType == TypeAddResource {
		return []string{"provision_resources"}
	}
	return []string{"netbox_allocate_ip", "create_vm", "ansible_bootstrap", "provision_resources"}
}

// compensateLocked откатывает частично созданные операцией артефакты:
//   - удаляет ресурсы из Result["resource_ids"] (только созданные этой операцией);
//   - удаляет VM из Result["vm_id"];
//   - освобождает IP-аллокации сервиса (ReleaseIPsByService), если операция
//     создавала IP/VM (для add_resource IP не трогаются: они принадлежат
//     существующим VM сервиса);
//   - для create_service переводит сервис в статус error (сам сервис остаётся);
//   - сбрасывает в pending бывшие done-шаги, чьи артефакты откатаны, чтобы Retry
//     выполнил их заново; упавший шаг (StepError) остаётся error;
//   - очищает из Result поля откатанных артефактов (deploy_id остаётся: деплой
//     не откатывается);
//   - пишет аудит "operation.compensated".
//
// Ошибки отката не прерывают остальные действия и возвращаются как
// предупреждение (ErrNotFound игнорируется — артефакт уже отсутствует).
func (e *Engine) compensateLocked(op *domain.Operation, req *Request) error {
	var warnings []string
	if ids := resultStrings(op.Result, "resource_ids"); len(ids) > 0 {
		for _, id := range ids {
			if err := e.store.DeleteResource(id); err != nil && !errors.Is(err, store.ErrNotFound) {
				warnings = append(warnings, fmt.Sprintf("удаление ресурса %s: %v", id, err))
			}
		}
		delete(op.Result, "resource_ids")
	}
	vmID := resultString(op.Result, "vm_id")
	if vmID != "" {
		if err := e.store.DeleteVM(vmID); err != nil && !errors.Is(err, store.ErrNotFound) {
			warnings = append(warnings, fmt.Sprintf("удаление VM %s: %v", vmID, err))
		}
		delete(op.Result, "vm_id")
	}
	hadIP := resultString(op.Result, "alloc_id") != "" || resultString(op.Result, "ip") != ""
	if (hadIP || vmID != "") && op.ServiceID != "" {
		// Для create_service сервис новый — его аллокации принадлежат операции.
		if err := e.store.ReleaseIPsByService(op.ServiceID); err != nil {
			warnings = append(warnings, fmt.Sprintf("освобождение IP: %v", err))
		}
	}
	for _, key := range []string{"alloc_id", "ip", "address", "endpoints", "links", "message"} {
		delete(op.Result, key)
	}
	if req.Type == TypeCreateService && op.ServiceID != "" {
		if svc, err := e.store.GetService(op.ServiceID); err == nil {
			svc.Status = domain.ServiceError
			if uerr := e.store.UpdateService(svc); uerr != nil {
				warnings = append(warnings, fmt.Sprintf("статус сервиса %s: %v", op.ServiceID, uerr))
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			warnings = append(warnings, fmt.Sprintf("чтение сервиса %s: %v", op.ServiceID, err))
		}
	}
	reset := compensatedSteps(op.Type)
	for i := range op.Steps {
		if op.Steps[i].Status != domain.StepDone || !slices.Contains(reset, op.Steps[i].Name) {
			continue
		}
		op.Steps[i].Status = domain.StepPending
		op.Steps[i].Message = ""
		op.Steps[i].StartedAt = time.Time{}
		op.Steps[i].FinishedAt = time.Time{}
	}
	detail := fmt.Sprintf("Операция %s откатана после ошибки: %s", op.Type, op.Error)
	e.audit(auditUser(req), op.GroupID, "operation.compensated", op.ID, detail)
	if len(warnings) > 0 {
		return errors.New(strings.Join(warnings, "; "))
	}
	return nil
}

// --- вспомогательные функции ---

// auditUser — пользователь для аудита; пустой заменяется на "system".
func auditUser(req *Request) string {
	if req != nil && req.UserID != "" {
		return req.UserID
	}
	return "system"
}

// resourceKey — ключ идемпотентности ресурса в рамках сервиса.
func resourceKey(rt domain.ResourceType, name string) string {
	return string(rt) + "\x00" + name
}

// findVMByOperation ищет VM, созданную данной операцией.
func (e *Engine) findVMByOperation(serviceID, operationID string) (domain.VM, bool, error) {
	vms, err := e.store.ListVMsByService(serviceID)
	if err != nil {
		return domain.VM{}, false, err
	}
	for _, vm := range vms {
		if vm.OperationID == operationID {
			return vm, true, nil
		}
	}
	return domain.VM{}, false, nil
}

// vmSpecFromRequest извлекает cpu/ram для VM из ресурсов cpu/ram запроса
// (Params: cores для cpu, gb для ram); по умолчанию 2/4.
func vmSpecFromRequest(req *Request) (cpu, ram int) {
	cpu, ram = 2, 4
	if req == nil {
		return cpu, ram
	}
	for _, spec := range req.Resources {
		switch spec.Type {
		case domain.ResourceCPU:
			if v, ok := intParam(spec.Params, "cores", "value", "cpu"); ok && v > 0 {
				cpu = v
			}
		case domain.ResourceRAM:
			if v, ok := intParam(spec.Params, "gb", "value", "ram", "size"); ok && v > 0 {
				ram = v
			}
		}
	}
	return cpu, ram
}

// intParam достаёт целое из map[string]any (int, int64, json.Number или
// целочисленный float64 — числа после JSON-декодирования приходят как float64).
func intParam(params map[string]any, keys ...string) (int, bool) {
	if params == nil {
		return 0, false
	}
	for _, k := range keys {
		v, ok := params[k]
		if !ok {
			continue
		}
		switch n := v.(type) {
		case int:
			return n, true
		case int64:
			return int(n), true
		case float64:
			if n == math.Trunc(n) {
				return int(n), true
			}
		case json.Number:
			if i, err := n.Int64(); err == nil {
				return int(i), true
			}
		}
	}
	return 0, false
}

// resultString читает строковое значение из Operation.Result.
func resultString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

// resultStrings читает слайс строк из Operation.Result, поддерживая []string и
// []any (после JSON-сериализации в PostgreSQL слайс придёт как []any).
func resultStrings(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	switch v := m[key].(type) {
	case []string:
		return slices.Clone(v)
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// fakeCommitSHA — детерминированный 40-символьный commit SHA для мок-деплоя.
func fakeCommitSHA(parts ...any) string {
	var b strings.Builder
	for _, p := range parts {
		fmt.Fprintf(&b, "%v|", p)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:20])
}
