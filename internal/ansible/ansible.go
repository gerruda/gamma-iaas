// Package ansible запускает реальный ansible-playbook для шага bootstrap.
// Если ansible не установлен, workflow использует встроенную симуляцию.
package ansible

import (
	"context"
	"fmt"
	"os/exec"
	"sort"
)

// Runner вызывает ansible-playbook локально (connection=local).
type Runner struct {
	Playbook string
}

// New создаёт runner; playbook по умолчанию.
func New(playbook string) *Runner {
	return &Runner{Playbook: playbook}
}

// Run выполняет playbook с extra-vars. Возвращает stdout+stderr.
// Сигнатура структурно совпадает с workflow.AnsibleRunner.
func (r *Runner) Run(ctx context.Context, playbook string, vars map[string]string) (string, error) {
	if playbook == "" {
		playbook = r.Playbook
	}
	args := []string{"-i", "localhost,", "-c", "local", playbook}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "-e", fmt.Sprintf("%s=%s", k, vars[k]))
	}
	cmd := exec.CommandContext(ctx, "ansible-playbook", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("ansible-playbook: %w", err)
	}
	return string(out), nil
}

// Available сообщает, установлен ли ansible-playbook в PATH.
func Available() bool {
	_, err := exec.LookPath("ansible-playbook")
	return err == nil
}
