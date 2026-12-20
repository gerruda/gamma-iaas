package main

import (
	"net"
	"strconv"
	"strings"
	"testing"
)

func TestListenWithFallbackPicksNextPort(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("занять тестовый порт: %v", err)
	}
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port
	busyAddr := "127.0.0.1:" + strconv.Itoa(busyPort)

	lis, actual, err := listenWithFallback(busyAddr, 10)
	if err != nil {
		t.Fatalf("listenWithFallback(%s): %v", busyAddr, err)
	}
	defer lis.Close()
	if actual == busyAddr {
		t.Fatalf("ожидался запасной порт, получен %s", actual)
	}
	_, portStr, err := net.SplitHostPort(actual)
	if err != nil {
		t.Fatalf("actual=%q: %v", actual, err)
	}
	if portStr == strconv.Itoa(busyPort) {
		t.Fatalf("фактический порт совпал с занятым: %s", actual)
	}
	// Занятый порт продолжает слушать исходный listener.
	if c, derr := net.Dial("tcp", busy.Addr().String()); derr != nil {
		t.Fatalf("исходный занятый порт перестал слушаться: %v", derr)
	} else {
		_ = c.Close()
	}
}

func TestListenWithFallbackRespectsAttempts(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("занять тестовый порт: %v", err)
	}
	defer busy.Close()
	addr := busy.Addr().String()

	if _, _, err := listenWithFallback(addr, 1); err == nil {
		t.Fatal("при attempts=1 и занятом порте ожидалась ошибка")
	}
}

func TestListenWithFallbackInvalidAddr(t *testing.T) {
	if _, _, err := listenWithFallback("not-an-addr", 3); err == nil {
		t.Fatal("ожидалась ошибка для некорректного адреса")
	}
	if _, _, err := listenWithFallback("127.0.0.1:99999", 3); err == nil {
		t.Fatal("ожидалась ошибка для некорректного порта")
	}
}

func TestListenWithFallbackEphemeralPort(t *testing.T) {
	lis, actual, err := listenWithFallback("127.0.0.1:0", 1)
	if err != nil {
		t.Fatalf("listenWithFallback(:0): %v", err)
	}
	defer lis.Close()
	_, portStr, err := net.SplitHostPort(actual)
	if err != nil {
		t.Fatalf("actual=%q: %v", actual, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 {
		t.Fatalf("ожидался реальный порт для :0, получен %q", actual)
	}
}

func TestAccessURLs(t *testing.T) {
	urls := accessURLs("http", ":8080")
	if len(urls) == 0 || urls[0] != "http://127.0.0.1:8080" {
		t.Fatalf("accessURLs(:8080) = %v", urls)
	}
	urls = accessURLs("http", "0.0.0.0:9000")
	if len(urls) == 0 || urls[0] != "http://127.0.0.1:9000" {
		t.Fatalf("accessURLs(0.0.0.0:9000) = %v", urls)
	}
	urls = accessURLs("http", "127.0.0.1:7000")
	if len(urls) != 1 || urls[0] != "http://127.0.0.1:7000" {
		t.Fatalf("accessURLs(127.0.0.1:7000) = %v", urls)
	}
}

func TestAccessTargets(t *testing.T) {
	targets := accessTargets(":50051")
	if len(targets) == 0 || targets[0] != "127.0.0.1:50051" {
		t.Fatalf("accessTargets(:50051) = %v", targets)
	}
	targets = accessTargets("127.0.0.1:6000")
	if len(targets) != 1 || targets[0] != "127.0.0.1:6000" {
		t.Fatalf("accessTargets(127.0.0.1:6000) = %v", targets)
	}
}

func TestIsAddrInUse(t *testing.T) {
	if !isAddrInUse(&net.OpError{Err: errString("bind: address already in use")}) {
		t.Fatal("ожидалось true для address already in use")
	}
	if isAddrInUse(&net.OpError{Err: errString("permission denied")}) {
		t.Fatal("ожидалось false для permission denied")
	}
	if isAddrInUse(nil) {
		t.Fatal("ожидалось false для nil")
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// TestStartupBannerSmoke — баннер содержит ключевые подстроки.
func TestStartupBannerSmoke(t *testing.T) {
	// Не перехватываем log (печатается в stderr); проверяем сборку URL/целей,
	// которую использует баннер.
	urls := accessURLs("http", ":8080")
	targets := accessTargets(":50051")
	joined := strings.Join(urls, " ") + " " + strings.Join(targets, " ")
	for _, want := range []string{"http://127.0.0.1:8080", "127.0.0.1:50051"} {
		if !strings.Contains(joined, want) {
			t.Errorf("баннер не содержит %q: %s", want, joined)
		}
	}
}
