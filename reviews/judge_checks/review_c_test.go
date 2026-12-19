// Package judgechecks содержит дополнительные проверки judge-агента
// (Review C: internal/etcdx + internal/settings). Тесты дополняют пакетные:
// гонки Close/cancel/Set, идемпотентность Close, expired-deadline ctx,
// отсутствие утечки горутин Watch, интеграция схем seed ↔ settings.
package judgechecks

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"gamma-iaas/internal/domain"
	"gamma-iaas/internal/etcdx"
	"gamma-iaas/internal/settings"
	"gamma-iaas/internal/store"
)

// waitClosed дочитывает канал до закрытия с таймаутом.
func waitClosed(t *testing.T, ch <-chan etcdx.Event, what string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatalf("%s: watch-канал не закрылся за 2s", what)
		}
	}
}

// waitGoroutines ждёт, пока число горутин опустится до limit (с таймаутом).
func waitGoroutines(t *testing.T, limit int, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if n := runtime.NumGoroutine(); n <= limit {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: утечка горутин: NumGoroutine=%d, ожидалось <= %d", what, runtime.NumGoroutine(), limit)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestEtcdxCloseCancelRace: одновременные Close (несколько горутин), отмена ctx
// watch и записи не должны давать панику (send on closed channel) и обязаны
// закрыть watch-канал. Прогонять под -race.
func TestEtcdxCloseCancelRace(t *testing.T) {
	for round := 0; round < 40; round++ {
		st := etcdx.NewMemory()
		ctx, cancel := context.WithCancel(context.Background())
		ch, err := st.Watch(ctx, "/r/")
		if err != nil {
			t.Fatalf("round %d: Watch: %v", round, err)
		}

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if err := st.Set(context.Background(), "/r/k", "v"); err != nil && !errors.Is(err, etcdx.ErrClosed) {
					t.Errorf("round %d: Set: %v", round, err)
					return
				}
			}
		}()
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := st.Close(); err != nil {
					t.Errorf("round %d: Close: %v", round, err)
				}
			}()
		}
		cancel()
		wg.Wait()
		waitClosed(t, ch, "Close/cancel race")
	}
}

// TestEtcdxConcurrentCloseIsSafe: параллельные Close идемпотентны, все
// watch-каналы закрываются, последующие операции — ErrClosed.
func TestEtcdxConcurrentCloseIsSafe(t *testing.T) {
	st := etcdx.NewMemory()
	ctx := context.Background()
	const watchers = 10
	chans := make([]<-chan etcdx.Event, 0, watchers)
	for i := 0; i < watchers; i++ {
		ch, err := st.Watch(ctx, "/c/")
		if err != nil {
			t.Fatalf("Watch #%d: %v", i, err)
		}
		chans = append(chans, ch)
	}
	if err := st.Set(ctx, "/c/k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := st.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
		}()
	}
	wg.Wait()

	for i, ch := range chans {
		waitClosed(t, ch, "concurrent Close")
		_ = i
	}
	if err := st.Set(ctx, "/c/k2", "v"); !errors.Is(err, etcdx.ErrClosed) {
		t.Errorf("Set after Close err = %v, want ErrClosed", err)
	}
	if _, err := st.Watch(ctx, "/c/"); !errors.Is(err, etcdx.ErrClosed) {
		t.Errorf("Watch after Close err = %v, want ErrClosed", err)
	}
}

// TestEtcdxExpiredDeadlineContext: ctx с истёкшим deadline (не Canceled) —
// все методы возвращают ошибку контекста и не меняют данные.
func TestEtcdxExpiredDeadlineContext(t *testing.T) {
	st := etcdx.NewMemory()
	defer st.Close()
	if err := st.Set(context.Background(), "/k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	if _, err := st.Get(ctx, "/k"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Get(expired) err = %v, want DeadlineExceeded", err)
	}
	if err := st.Set(ctx, "/k", "v2"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Set(expired) err = %v, want DeadlineExceeded", err)
	}
	if err := st.Delete(ctx, "/k"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Delete(expired) err = %v, want DeadlineExceeded", err)
	}
	if _, err := st.List(ctx, "/"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("List(expired) err = %v, want DeadlineExceeded", err)
	}
	if _, err := st.Watch(ctx, "/"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Watch(expired) err = %v, want DeadlineExceeded", err)
	}
	if v, err := st.Get(context.Background(), "/k"); err != nil || v != "v" {
		t.Errorf("данные изменены отменённым ctx: Get = %q, %v", v, err)
	}
}

// TestEtcdxWatchGoroutinesExit: горутины, созданные Watch, завершаются после
// отмены ctx (даже без Close) и после Close (даже с Background ctx).
func TestEtcdxWatchGoroutinesExit(t *testing.T) {
	// Прогрев рантайма, чтобы baseline был стабильным.
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	// (1) Подписчики с отменяемым ctx: cancel → канал закрыт → горутина вышла.
	st := etcdx.NewMemory()
	const n = 40
	chans := make([]<-chan etcdx.Event, 0, n)
	cancels := make([]context.CancelFunc, 0, n)
	for i := 0; i < n; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cancels = append(cancels, cancel)
		ch, err := st.Watch(ctx, "/g/")
		if err != nil {
			t.Fatalf("Watch #%d: %v", i, err)
		}
		chans = append(chans, ch)
	}
	for _, cancel := range cancels {
		cancel()
	}
	for i, ch := range chans {
		waitClosed(t, ch, "cancel")
		_ = i
	}
	waitGoroutines(t, baseline+2, "после cancel")
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// (2) Подписчики с Background ctx: Close → канал закрыт → горутина вышла.
	base2 := runtime.NumGoroutine()
	st2 := etcdx.NewMemory()
	ch, err := st2.Watch(context.Background(), "/b/")
	if err != nil {
		t.Fatalf("Watch(background): %v", err)
	}
	if err := st2.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	waitClosed(t, ch, "Close with background ctx")
	waitGoroutines(t, base2+2, "после Close")
}

// TestSeedSchemasValidateWithSettings: все схемы настроек из SeedDemo должны
// проходить settings.Defaults/ValidateAll/Normalize, а мусорные значения —
// отклоняться; покрыты все 7 типов.
func TestSeedSchemasValidateWithSettings(t *testing.T) {
	s := store.NewMemory()
	if err := store.SeedDemo(s); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	services, err := s.ListServices()
	if err != nil || len(services) == 0 {
		t.Fatalf("ListServices = %d, %v", len(services), err)
	}

	seenTypes := map[domain.SettingType]bool{}
	for _, svc := range services {
		if len(svc.SettingsSchema) == 0 {
			t.Errorf("сервис %s: пустая SettingsSchema", svc.Slug)
			continue
		}
		defaults := settings.Defaults(svc.SettingsSchema)
		if len(defaults) != len(svc.SettingsSchema) {
			t.Errorf("сервис %s: len(Defaults)=%d, want %d", svc.Slug, len(defaults), len(svc.SettingsSchema))
		}
		if err := settings.ValidateAll(svc.SettingsSchema, defaults); err != nil {
			t.Errorf("сервис %s: defaults не проходят ValidateAll: %v", svc.Slug, err)
		}
		if err := settings.ValidateAll(svc.SettingsSchema, map[string]string{"__unknown__": "x"}); !errors.Is(err, settings.ErrInvalid) {
			t.Errorf("сервис %s: неизвестный ключ err = %v, want ErrInvalid", svc.Slug, err)
		}
		for _, sc := range svc.SettingsSchema {
			seenTypes[sc.Type] = true
			norm, err := settings.Normalize(sc, sc.Default)
			if err != nil {
				t.Errorf("сервис %s ключ %s: Normalize(default=%q): %v", svc.Slug, sc.Key, sc.Default, err)
				continue
			}
			if err := settings.Validate(sc, norm); err != nil {
				t.Errorf("сервис %s ключ %s: нормализованное значение %q невалидно: %v", svc.Slug, sc.Key, norm, err)
			}
			norm2, err := settings.Normalize(sc, norm)
			if err != nil || norm2 != norm {
				t.Errorf("сервис %s ключ %s: Normalize не идемпотентна: %q -> %q (%v)", svc.Slug, sc.Key, norm, norm2, err)
			}
			// Заведомо мусорное значение (NUL) должно отклоняться для всех типов, кроме string.
			if sc.Type != domain.SettingString {
				if err := settings.Validate(sc, "\x00"); !errors.Is(err, settings.ErrInvalid) {
					t.Errorf("сервис %s ключ %s (%s): мусорное значение err = %v, want ErrInvalid", svc.Slug, sc.Key, sc.Type, err)
				}
			}
		}
	}
	for _, typ := range []domain.SettingType{
		domain.SettingString, domain.SettingInt, domain.SettingFloat, domain.SettingBool,
		domain.SettingJSON, domain.SettingDuration, domain.SettingSize,
	} {
		if !seenTypes[typ] {
			t.Errorf("в схемах seed нет типа %q", typ)
		}
	}
}
