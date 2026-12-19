package etcdx

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// recvEvent ждёт событие из канала watch; падает по таймауту.
func recvEvent(t *testing.T, ch <-chan Event, timeout time.Duration) Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("watch-канал закрылся неожиданно")
		}
		return ev
	case <-time.After(timeout):
		t.Fatal("таймаут ожидания события watch")
		return Event{}
	}
}

// expectNoEvent проверяет, что за отведённое время событий не пришло.
func expectNoEvent(t *testing.T, ch <-chan Event, wait time.Duration) {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("watch-канал закрылся неожиданно")
		}
		t.Fatalf("неожиданное событие: %+v", ev)
	case <-time.After(wait):
	}
}

// expectClosedDraining читает канал до закрытия (буферизованные события игнорируются).
func expectClosedDraining(t *testing.T, ch <-chan Event, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("watch-канал не был закрыт")
		}
	}
}

func TestMemoryCRUD(t *testing.T) {
	st := NewMemory()
	defer st.Close()
	ctx := context.Background()

	if _, err := st.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(missing) err = %v, want ErrNotFound", err)
	}
	if err := st.Set(ctx, "/a/one", "1"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if v, err := st.Get(ctx, "/a/one"); err != nil || v != "1" {
		t.Fatalf("Get(/a/one) = %q, %v, want 1", v, err)
	}
	// Перезапись и пустое значение.
	if err := st.Set(ctx, "/a/one", "2"); err != nil {
		t.Fatalf("Set(overwrite): %v", err)
	}
	if v, _ := st.Get(ctx, "/a/one"); v != "2" {
		t.Fatalf("Get after overwrite = %q, want 2", v)
	}
	if err := st.Set(ctx, "/a/empty", ""); err != nil {
		t.Fatalf("Set(empty value): %v", err)
	}
	if v, err := st.Get(ctx, "/a/empty"); err != nil || v != "" {
		t.Fatalf("Get(empty value) = %q, %v, want %q, nil", v, err, "")
	}

	if err := st.Delete(ctx, "/a/one"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := st.Get(ctx, "/a/one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete err = %v, want ErrNotFound", err)
	}
	if err := st.Delete(ctx, "/a/one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete(missing) err = %v, want ErrNotFound", err)
	}
	if err := st.Delete(ctx, "never-existed"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete(unknown) err = %v, want ErrNotFound", err)
	}
}

func TestMemoryListByPrefix(t *testing.T) {
	st := NewMemory()
	defer st.Close()
	ctx := context.Background()

	// Пустой List — пустая (не nil) map.
	empty, err := st.List(ctx, "")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("List(empty store) = %#v, %v, want empty non-nil map", empty, err)
	}

	pairs := []struct{ k, v string }{
		{"/gamma/services/billing-api/config/http.port", "8080"},
		{"/gamma/services/billing-api/config/log.level", "info"},
		{"/gamma/services/billing-worker/config/log.level", "info"},
		{"/gamma/services/billing-api/config/nested/a/b", "deep"},
		{"/gamma/services/billing-api/configx/other", "prefix-trap"},
		{"/other", "x"},
	}
	for _, p := range pairs {
		if err := st.Set(ctx, p.k, p.v); err != nil {
			t.Fatalf("Set(%s): %v", p.k, err)
		}
	}

	got, err := st.List(ctx, "/gamma/services/billing-api/config/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := map[string]string{
		"/gamma/services/billing-api/config/http.port":  "8080",
		"/gamma/services/billing-api/config/log.level":  "info",
		"/gamma/services/billing-api/config/nested/a/b": "deep",
	}
	if len(got) != len(want) {
		t.Fatalf("List = %#v, want %#v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("List[%q] = %q, want %q", k, got[k], v)
		}
	}
	// Возвращённая map — копия: мутация не влияет на хранилище.
	got["/gamma/services/billing-api/config/http.port"] = "hacked"
	got["/injected"] = "x"
	again, err := st.List(ctx, "/gamma/services/billing-api/config/")
	if err != nil || again["/gamma/services/billing-api/config/http.port"] != "8080" || len(again) != 3 {
		t.Fatalf("List returned aliased map: %#v, %v", again, err)
	}

	all, err := st.List(ctx, "")
	if err != nil || len(all) != len(pairs) {
		t.Fatalf("List(all) len = %d, %v, want %d", len(all), err, len(pairs))
	}
	if none, err := st.List(ctx, "/no-such-prefix/"); err != nil || none == nil || len(none) != 0 {
		t.Fatalf("List(no matches) = %#v, %v, want empty non-nil map", none, err)
	}
	// Префикс без завершающего "/" матчит всё, что начинается с него.
	trap, err := st.List(ctx, "/gamma/services/billing-api/config")
	if err != nil || len(trap) != 4 || trap["/gamma/services/billing-api/configx/other"] != "prefix-trap" {
		t.Fatalf("List(prefix without slash) = %#v, %v", trap, err)
	}
}

func TestMemoryContextCancelled(t *testing.T) {
	st := NewMemory()
	defer st.Close()
	if err := st.Set(context.Background(), "/k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := st.Get(ctx, "/k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get(cancelled ctx) err = %v, want context.Canceled", err)
	}
	if err := st.Set(ctx, "/k", "v2"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Set(cancelled ctx) err = %v, want context.Canceled", err)
	}
	if err := st.Delete(ctx, "/k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete(cancelled ctx) err = %v, want context.Canceled", err)
	}
	if _, err := st.List(ctx, "/"); !errors.Is(err, context.Canceled) {
		t.Fatalf("List(cancelled ctx) err = %v, want context.Canceled", err)
	}
	if _, err := st.Watch(ctx, "/"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Watch(cancelled ctx) err = %v, want context.Canceled", err)
	}
	// Отменённый контекст не должен был изменить данные.
	if v, err := st.Get(context.Background(), "/k"); err != nil || v != "v" {
		t.Fatalf("Get after cancelled ops = %q, %v, want v", v, err)
	}
}

func TestMemoryWatchPutDelete(t *testing.T) {
	st := NewMemory()
	defer st.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch, err := st.Watch(ctx, "/gamma/services/billing-api/config/")
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}

	// put по нужному префиксу
	if err := st.Set(ctx, "/gamma/services/billing-api/config/http.port", "8080"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	ev := recvEvent(t, ch, time.Second)
	if ev.Key != "/gamma/services/billing-api/config/http.port" || ev.Value != "8080" || ev.Type != EventPut {
		t.Fatalf("put event = %+v", ev)
	}

	// put по чужому префиксу — события нет
	if err := st.Set(ctx, "/gamma/services/billing-worker/config/log.level", "info"); err != nil {
		t.Fatalf("Set(foreign): %v", err)
	}
	expectNoEvent(t, ch, 100*time.Millisecond)

	// перезапись того же ключа — снова put с новым значением
	if err := st.Set(ctx, "/gamma/services/billing-api/config/http.port", "8081"); err != nil {
		t.Fatalf("Set(overwrite): %v", err)
	}
	ev = recvEvent(t, ch, time.Second)
	if ev.Key != "/gamma/services/billing-api/config/http.port" || ev.Value != "8081" || ev.Type != EventPut {
		t.Fatalf("overwrite event = %+v", ev)
	}

	// delete — событие delete с пустым значением
	if err := st.Delete(ctx, "/gamma/services/billing-api/config/http.port"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	ev = recvEvent(t, ch, time.Second)
	if ev.Key != "/gamma/services/billing-api/config/http.port" || ev.Value != "" || ev.Type != EventDelete {
		t.Fatalf("delete event = %+v", ev)
	}

	// чужие delete/Set не приходят
	if err := st.Delete(ctx, "/gamma/services/billing-worker/config/log.level"); err != nil {
		t.Fatalf("Delete(foreign): %v", err)
	}
	expectNoEvent(t, ch, 100*time.Millisecond)
}

func TestMemoryWatchMultipleSubscribers(t *testing.T) {
	st := NewMemory()
	defer st.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	chAll, err := st.Watch(ctx, "/a/")
	if err != nil {
		t.Fatalf("Watch(/a/): %v", err)
	}
	chDeep, err := st.Watch(ctx, "/a/b/")
	if err != nil {
		t.Fatalf("Watch(/a/b/): %v", err)
	}
	chOther, err := st.Watch(ctx, "/z/")
	if err != nil {
		t.Fatalf("Watch(/z/): %v", err)
	}

	// Событие в /a/b/c видят первые два подписчика, но не третий.
	if err := st.Set(ctx, "/a/b/c", "1"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	for _, ch := range []<-chan Event{chAll, chDeep} {
		ev := recvEvent(t, ch, time.Second)
		if ev.Key != "/a/b/c" || ev.Value != "1" || ev.Type != EventPut {
			t.Fatalf("subscriber event = %+v", ev)
		}
	}
	expectNoEvent(t, chOther, 100*time.Millisecond)

	// Событие в /a/x видит только широкий подписчик.
	if err := st.Set(ctx, "/a/x", "2"); err != nil {
		t.Fatalf("Set(/a/x): %v", err)
	}
	if ev := recvEvent(t, chAll, time.Second); ev.Key != "/a/x" || ev.Value != "2" {
		t.Fatalf("/a/ subscriber event = %+v", ev)
	}
	expectNoEvent(t, chDeep, 100*time.Millisecond)

	// Удаление в /a/b/ — оба подписчика.
	if err := st.Delete(ctx, "/a/b/c"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for _, ch := range []<-chan Event{chAll, chDeep} {
		ev := recvEvent(t, ch, time.Second)
		if ev.Key != "/a/b/c" || ev.Type != EventDelete {
			t.Fatalf("delete subscriber event = %+v", ev)
		}
	}
}

func TestMemoryWatchCancelClosesChannel(t *testing.T) {
	st := NewMemory()
	defer st.Close()

	ctx, cancel := context.WithCancel(context.Background())
	ch, err := st.Watch(ctx, "/a/")
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	// До отмены события доставляются.
	if err := st.Set(ctx, "/a/k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	recvEvent(t, ch, time.Second)

	cancel()
	expectClosedDraining(t, ch, 2*time.Second)

	// Хранилище продолжает работать после отмены watch; запись не паникует.
	if err := st.Set(context.Background(), "/a/k", "v2"); err != nil {
		t.Fatalf("Set after watch cancel: %v", err)
	}
	if v, err := st.Get(context.Background(), "/a/k"); err != nil || v != "v2" {
		t.Fatalf("Get after watch cancel = %q, %v", v, err)
	}
}

func TestMemoryWatchCloseStore(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	ch, err := st.Watch(ctx, "/a/")
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if err := st.Set(ctx, "/a/k", "v"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	recvEvent(t, ch, time.Second)

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	expectClosedDraining(t, ch, 2*time.Second)
	// Повторный Close — без ошибки.
	if err := st.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	// После Close операции возвращают ErrClosed.
	if err := st.Set(ctx, "/a/k", "v2"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Set after Close err = %v, want ErrClosed", err)
	}
	if _, err := st.Get(ctx, "/a/k"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Get after Close err = %v, want ErrClosed", err)
	}
	if err := st.Delete(ctx, "/a/k"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Delete after Close err = %v, want ErrClosed", err)
	}
	if _, err := st.List(ctx, "/"); !errors.Is(err, ErrClosed) {
		t.Fatalf("List after Close err = %v, want ErrClosed", err)
	}
	if _, err := st.Watch(ctx, "/"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Watch after Close err = %v, want ErrClosed", err)
	}
}

func TestMemoryWatchSlowSubscriberDoesNotBlockWrites(t *testing.T) {
	st := NewMemory()
	defer st.Close()

	slowCtx, slowCancel := context.WithCancel(context.Background())
	defer slowCancel()
	slow, err := st.Watch(slowCtx, "/p/")
	if err != nil {
		t.Fatalf("Watch(slow): %v", err)
	}
	// Медленного подписчика не читаем — его буфер переполнится.

	const n = 500
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < n; i++ {
			if err := st.Set(context.Background(), fmt.Sprintf("/p/k%03d", i), "v"); err != nil {
				t.Errorf("Set: %v", err)
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Set заблокировался на медленном подписчике")
	}

	// Буфер slow заполнен до предела, лишние события отброшены (не накоплены).
	if got := len(slow); got != watchBufferSize {
		t.Fatalf("буфер медленного подписчика = %d, want %d (drop-политика)", got, watchBufferSize)
	}
	// После отмены ctx канал закрывается, буферизованные события дочитываются.
	slowCancel()
	expectClosedDraining(t, slow, 2*time.Second)

	// Записи не потерялись в хранилище.
	all, err := st.List(context.Background(), "/p/")
	if err != nil || len(all) != n {
		t.Fatalf("List = %d keys, %v, want %d", len(all), err, n)
	}
}

func TestMemoryWatchEventOrderAndFastSubscriber(t *testing.T) {
	st := NewMemory()
	defer st.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := st.Watch(ctx, "/o/")
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	// Последовательные Set/Delete без переполнения буфера: порядок сохраняется.
	for i := 0; i < 10; i++ {
		key := fmt.Sprintf("/o/k%d", i)
		if err := st.Set(ctx, key, fmt.Sprintf("v%d", i)); err != nil {
			t.Fatalf("Set: %v", err)
		}
		if ev := recvEvent(t, ch, time.Second); ev.Key != key || ev.Type != EventPut || ev.Value != fmt.Sprintf("v%d", i) {
			t.Fatalf("put #%d = %+v", i, ev)
		}
	}
	for i := 0; i < 10; i++ {
		key := fmt.Sprintf("/o/k%d", i)
		if err := st.Delete(ctx, key); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if ev := recvEvent(t, ch, time.Second); ev.Key != key || ev.Type != EventDelete {
			t.Fatalf("delete #%d = %+v", i, ev)
		}
	}
}

func TestMemoryConcurrentAccess(t *testing.T) {
	st := NewMemory()
	defer st.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch, err := st.Watch(ctx, "/c/")
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	// Активно вычитываем watch, чтобы не упираться в буфер.
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		for range ch {
		}
	}()

	const writers, perWriter = 8, 40
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				key := fmt.Sprintf("/c/w%d/k%d", w, i)
				if err := st.Set(ctx, key, "v"); err != nil {
					t.Errorf("Set: %v", err)
					return
				}
				if _, err := st.Get(ctx, key); err != nil {
					t.Errorf("Get: %v", err)
					return
				}
			}
		}(w)
	}
	// Параллельные читатели List не должны видеть гонок/паник.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if _, err := st.List(ctx, "/c/"); err != nil {
					t.Errorf("List: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	cancel()
	<-drainDone

	all, err := st.List(context.Background(), "/c/")
	if err != nil || len(all) != writers*perWriter {
		t.Fatalf("List = %d keys, %v, want %d", len(all), err, writers*perWriter)
	}
}

func TestMemoryWatchCancelDuringWrites(t *testing.T) {
	st := NewMemory()
	defer st.Close()

	// Отмена watch во время активных записей не должна приводить к панике
	// (send on closed channel) — проверяется и под -race.
	for round := 0; round < 20; round++ {
		ctx, cancel := context.WithCancel(context.Background())
		_, err := st.Watch(ctx, "/r/")
		if err != nil {
			t.Fatalf("Watch: %v", err)
		}
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_ = st.Set(context.Background(), "/r/k", "v")
			}
		}()
		cancel()
		wg.Wait()
	}
}

func TestMemoryCloseWhileWatching(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	ch1, err := st.Watch(ctx, "/a/")
	if err != nil {
		t.Fatalf("Watch#1: %v", err)
	}
	ch2, err := st.Watch(ctx, "/a/")
	if err != nil {
		t.Fatalf("Watch#2: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	expectClosedDraining(t, ch1, 2*time.Second)
	expectClosedDraining(t, ch2, 2*time.Second)
}
