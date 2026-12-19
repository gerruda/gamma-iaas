package ansible

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// fakeAnsibleScript — shell-скрипт, эмулирующий ansible-playbook.
// Печатает аргументы (по одному на строке) между маркерами ARGS_BEGIN/ARGS_END;
// при FAKE_ANSIBLE_EXIT != 0 завершается с этим кодом и пишет ошибку в stderr.
// Использует только встроенные команды sh — работает при пустом PATH.
const fakeAnsibleScript = `#!/bin/sh
printf 'ARGS_BEGIN\n'
for a in "$@"; do
  printf '%s\n' "$a"
done
printf 'ARGS_END\n'
if [ -n "$FAKE_ANSIBLE_STDOUT" ]; then
  printf '%s\n' "$FAKE_ANSIBLE_STDOUT"
fi
if [ -n "$FAKE_ANSIBLE_EXIT" ]; then
  printf 'fake ansible error: playbook failed\n' >&2
  exit "$FAKE_ANSIBLE_EXIT"
fi
exit 0
`

// installFakeAnsible создаёт исполняемый ansible-playbook в temp-каталоге и
// делает этот каталог единственным содержимым PATH (реальный ansible не нужен).
func installFakeAnsible(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("фейковый ansible-playbook — shell-скрипт (только unix)")
	}
	dir := t.TempDir()
	writeFakeAnsible(t, dir, 0o755)
	t.Setenv("PATH", dir)
	return dir
}

func writeFakeAnsible(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, "ansible-playbook")
	if err := os.WriteFile(path, []byte(fakeAnsibleScript), mode); err != nil {
		t.Fatalf("запись фейкового ansible-playbook: %v", err)
	}
	return path
}

// extractArgs вытаскивает список аргументов из вывода фейкового скрипта.
func extractArgs(t *testing.T, out string) []string {
	t.Helper()
	const begin, end = "ARGS_BEGIN\n", "ARGS_END"
	start := strings.Index(out, begin)
	stop := strings.Index(out, end)
	if start < 0 || stop < 0 || stop < start {
		t.Fatalf("в выводе нет маркеров аргументов:\n%s", out)
	}
	block := out[start+len(begin) : stop]
	block = strings.TrimSuffix(block, "\n")
	if block == "" {
		return nil
	}
	return strings.Split(block, "\n")
}

func TestNew(t *testing.T) {
	r := New("ansible/bootstrap.yml")
	if r == nil {
		t.Fatal("New returned nil")
	}
	if r.Playbook != "ansible/bootstrap.yml" {
		t.Fatalf("Playbook = %q", r.Playbook)
	}
}

func TestRunnerRunPassesArgs(t *testing.T) {
	installFakeAnsible(t)
	t.Setenv("FAKE_ANSIBLE_EXIT", "")
	t.Setenv("FAKE_ANSIBLE_STDOUT", "")

	r := New("ansible/bootstrap.yml")
	// Ключи намеренно не по алфавиту: аргументы -e должны идти в отсортированном порядке.
	vars := map[string]string{
		"service":      "billing-api",
		"ip":           "10.10.0.5",
		"operation_id": "op-42",
		"cpu":          "2",
		"ram":          "4",
	}
	out, err := r.Run(context.Background(), "playbooks/custom.yml", vars)
	if err != nil {
		t.Fatalf("Run: %v (out=%q)", err, out)
	}

	want := []string{
		"-i", "localhost,", "-c", "local", "playbooks/custom.yml",
		"-e", "cpu=2",
		"-e", "ip=10.10.0.5",
		"-e", "operation_id=op-42",
		"-e", "ram=4",
		"-e", "service=billing-api",
	}
	if got := extractArgs(t, out); !reflect.DeepEqual(got, want) {
		t.Fatalf("аргументы ansible-playbook:\n got %q\nwant %q", got, want)
	}
}

func TestRunnerPlaybookFallbackAndNoVars(t *testing.T) {
	installFakeAnsible(t)
	t.Setenv("FAKE_ANSIBLE_EXIT", "")

	r := New("ansible/bootstrap.yml")

	t.Run("empty playbook arg falls back to runner Playbook, nil vars", func(t *testing.T) {
		out, err := r.Run(context.Background(), "", nil)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		want := []string{"-i", "localhost,", "-c", "local", "ansible/bootstrap.yml"}
		if got := extractArgs(t, out); !reflect.DeepEqual(got, want) {
			t.Fatalf("аргументы:\n got %q\nwant %q", got, want)
		}
	})

	t.Run("empty vars map adds no -e", func(t *testing.T) {
		out, err := r.Run(context.Background(), "", map[string]string{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		want := []string{"-i", "localhost,", "-c", "local", "ansible/bootstrap.yml"}
		if got := extractArgs(t, out); !reflect.DeepEqual(got, want) {
			t.Fatalf("аргументы:\n got %q\nwant %q", got, want)
		}
	})

	t.Run("explicit playbook overrides runner Playbook", func(t *testing.T) {
		out, err := r.Run(context.Background(), "other/playbook.yml", map[string]string{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		args := extractArgs(t, out)
		want := []string{"-i", "localhost,", "-c", "local", "other/playbook.yml"}
		if !reflect.DeepEqual(args, want) {
			t.Fatalf("аргументы:\n got %q\nwant %q", args, want)
		}
	})

	t.Run("value with space stays a single -e argument", func(t *testing.T) {
		out, err := r.Run(context.Background(), "pb.yml", map[string]string{"service": "my service"})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		args := extractArgs(t, out)
		want := []string{"-i", "localhost,", "-c", "local", "pb.yml", "-e", "service=my service"}
		if !reflect.DeepEqual(args, want) {
			t.Fatalf("аргументы:\n got %q\nwant %q", args, want)
		}
	})
}

func TestRunnerRunErrorOnNonZeroExit(t *testing.T) {
	installFakeAnsible(t)
	t.Setenv("FAKE_ANSIBLE_EXIT", "2")
	t.Setenv("FAKE_ANSIBLE_STDOUT", "partial stdout before failure")

	r := New("ansible/bootstrap.yml")
	out, err := r.Run(context.Background(), "ansible/bootstrap.yml", map[string]string{"service": "svc"})
	if err == nil {
		t.Fatalf("Run при exit 2: want error (out=%q)", out)
	}
	if !strings.Contains(err.Error(), "ansible-playbook:") {
		t.Errorf("err = %v, want префикс «ansible-playbook:»", err)
	}
	// Ошибка оборачивает *exec.ExitError — код возврата доступен через errors.As.
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("err = %v (%T), want wrapping *exec.ExitError", err, err)
	}
	if got := exitErr.ExitCode(); got != 2 {
		t.Errorf("ExitCode = %d, want 2", got)
	}
	// Возвращается stdout+stderr, накопленные до падения.
	if !strings.Contains(out, "partial stdout before failure") {
		t.Errorf("out = %q, want stdout фейкового playbook", out)
	}
	if !strings.Contains(out, "fake ansible error: playbook failed") {
		t.Errorf("out = %q, want stderr фейкового playbook", out)
	}
	// Аргументы при этом тоже были переданы.
	if args := extractArgs(t, out); len(args) == 0 || args[len(args)-1] != "service=svc" {
		t.Errorf("аргументы в выводе = %q, want заканчиваются service=svc", args)
	}
}

func TestRunnerContextCanceled(t *testing.T) {
	installFakeAnsible(t)
	t.Setenv("FAKE_ANSIBLE_EXIT", "")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out, err := New("ansible/bootstrap.yml").Run(ctx, "ansible/bootstrap.yml", map[string]string{"a": "b"})
	if err == nil {
		t.Fatalf("Run с отменённым ctx: want error (out=%q)", out)
	}
	if !strings.Contains(err.Error(), "ansible-playbook:") {
		t.Errorf("err = %v, want префикс «ansible-playbook:»", err)
	}
}

func TestAvailable(t *testing.T) {
	t.Run("not in PATH", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir()) // пустой каталог в PATH
		if Available() {
			t.Fatal("Available() = true, когда ansible-playbook отсутствует в PATH")
		}
	})

	t.Run("present in PATH", func(t *testing.T) {
		installFakeAnsible(t)
		if !Available() {
			t.Fatal("Available() = false, когда ansible-playbook есть в PATH")
		}
	})

	t.Run("non-executable file is not available", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("права на исполнение — unix-семантика")
		}
		dir := t.TempDir()
		writeFakeAnsible(t, dir, 0o644) // без бита исполнения
		t.Setenv("PATH", dir)
		if Available() {
			t.Fatal("Available() = true для неисполняемого файла ansible-playbook")
		}
	})
}
