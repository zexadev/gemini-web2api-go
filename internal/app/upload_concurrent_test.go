package app

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestUploadPendingBatchPreservesOrderAndBoundsConcurrency(t *testing.T) {
	old := uploadBytesFn
	t.Cleanup(func() { uploadBytesFn = old })

	var inFlight, maxSeen atomic.Int32
	uploadBytesFn = func(_ string, _ int, _ string, _ []byte, filename string, _ ...string) (string, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		// 让先启动的更晚完成，验证结果仍按输入顺序返回。
		delay := 5 * time.Millisecond
		if strings.HasPrefix(filename, "f0") || strings.HasPrefix(filename, "f1") {
			delay = 35 * time.Millisecond
		}
		time.Sleep(delay)
		return "/contrib_service/ttl_1d/" + filename, nil
	}

	items := make([]pendingUpload, 8)
	for i := range items {
		items[i] = pendingUpload{
			Data: []byte{byte(i)},
			Name: fmt.Sprintf("f%d.png", i),
			Kind: 1,
			Mime: "image/png",
		}
	}

	refs, err := uploadPendingBatch("SAPISID=test", 0, "", items)
	if err != nil {
		t.Fatalf("uploadPendingBatch failed: %v", err)
	}
	if len(refs) != len(items) {
		t.Fatalf("len(refs)=%d, want %d", len(refs), len(items))
	}
	for i, ref := range refs {
		want := "/contrib_service/ttl_1d/" + items[i].Name
		if ref.Ref != want || ref.Name != items[i].Name {
			t.Fatalf("refs[%d]=%+v, want Ref=%q Name=%q", i, ref, want, items[i].Name)
		}
	}
	if peak := maxSeen.Load(); peak < 2 || peak > maxConcurrentUploads {
		t.Fatalf("peak concurrency=%d, want in [2, %d]", peak, maxConcurrentUploads)
	}
}

func TestUploadPendingBatchReturnsFirstErrorInOrder(t *testing.T) {
	old := uploadBytesFn
	t.Cleanup(func() { uploadBytesFn = old })

	uploadBytesFn = func(_ string, _ int, _ string, _ []byte, filename string, _ ...string) (string, error) {
		switch filename {
		case "b.png":
			time.Sleep(20 * time.Millisecond)
			return "", errors.New("boom-b")
		case "d.png":
			return "", errors.New("boom-d")
		default:
			return "/contrib_service/ttl_1d/" + filename, nil
		}
	}

	items := []pendingUpload{
		{Data: []byte("1"), Name: "a.png", Kind: 1, Mime: "image/png"},
		{Data: []byte("2"), Name: "b.png", Kind: 1, Mime: "image/png"},
		{Data: []byte("3"), Name: "c.png", Kind: 1, Mime: "image/png"},
		{Data: []byte("4"), Name: "d.png", Kind: 1, Mime: "image/png"},
	}

	_, err := uploadPendingBatch("SAPISID=test", 0, "", items)
	if err == nil || !strings.Contains(err.Error(), "b.png") {
		t.Fatalf("err=%v, want error mentioning b.png", err)
	}
}

func TestGetXSRFSingleflightDedup(t *testing.T) {
	old := fetchAppTokensFn
	t.Cleanup(func() { fetchAppTokensFn = old })

	const ck = "SAPISID=sf-xsrf-test; SID=1"
	invalidateXSRF(ck)
	t.Cleanup(func() { invalidateXSRF(ck) })

	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	fetchAppTokensFn = func(string, int, string) (xsrfEntry, error) {
		if calls.Add(1) == 1 {
			started <- struct{}{}
		}
		<-release
		return xsrfEntry{token: "tok-sf", pushID: "push-sf", fetched: time.Now()}, nil
	}

	const n = 6
	results := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = getXSRF(ck, 0, "")
		}(i)
	}

	<-started
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()

	if c := calls.Load(); c != 1 {
		t.Fatalf("fetchAppTokensFn called %d times, want 1", c)
	}
	for i := 0; i < n; i++ {
		if errs[i] != nil || results[i] != "tok-sf" {
			t.Fatalf("goroutine %d got (%q, %v), want (%q, nil)", i, results[i], errs[i], "tok-sf")
		}
	}
}

func TestGetUploadTokensSingleflightDedup(t *testing.T) {
	old := fetchPageTokensFn
	t.Cleanup(func() { fetchPageTokensFn = old })

	const ck = "SAPISID=sf-upload-test; SID=2"
	invalidateXSRF(ck)
	t.Cleanup(func() { invalidateXSRF(ck) })

	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	fetchPageTokensFn = func(string, int, string) (xsrfEntry, error) {
		if calls.Add(1) == 1 {
			started <- struct{}{}
		}
		<-release
		return xsrfEntry{token: "tok-up", pushID: "push-up", pctx: "pctx-up", fetched: time.Now()}, nil
	}

	const n = 6
	pushIDs := make([]string, n)
	pctxs := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			pushIDs[idx], pctxs[idx], errs[idx] = getUploadTokens(ck, 0, "")
		}(i)
	}

	<-started
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()

	if c := calls.Load(); c != 1 {
		t.Fatalf("fetchPageTokensFn called %d times, want 1", c)
	}
	for i := 0; i < n; i++ {
		if errs[i] != nil || pushIDs[i] != "push-up" || pctxs[i] != "pctx-up" {
			t.Fatalf("goroutine %d got (%q, %q, %v), want (push-up, pctx-up, nil)", i, pushIDs[i], pctxs[i], errs[i])
		}
	}
}

// 三个请求等同一次 /app 抓取、抓取失败：每个请求都拿到错误（各自换号），但失败只记一次。
// 旧实现记了 3 次，连续 3 次就自动停用，一次偶发失败直接把号停掉。
func TestXSRFFlightFailureCountedOnce(t *testing.T) {
	old := fetchAppTokensFn
	t.Cleanup(func() { fetchAppTokensFn = old })
	const ck = "SAPISID=sf-fail-test; SID=1"
	id, err := accountAdd("sf-fail", ck, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = accountDelete(id) })
	invalidateXSRF(ck)
	t.Cleanup(func() { invalidateXSRF(ck) })

	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	fetchAppTokensFn = func(string, int, string) (xsrfEntry, error) {
		if calls.Add(1) == 1 {
			started <- struct{}{}
		}
		<-release
		return xsrfEntry{}, errMissingXSRFToken
	}
	const n = 3
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if _, errs[idx] = getXSRF(ck, 0, ""); errs[idx] != nil {
				markXSRFFailure(id, errs[idx])
			}
		}(i)
	}
	<-started
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()

	if c := calls.Load(); c != 1 {
		t.Fatalf("fetchAppTokensFn called %d times, want 1", c)
	}
	for i, err := range errs {
		if !errors.Is(err, errMissingXSRFToken) || !xsrfErrBlamesCookie(err) {
			t.Fatalf("goroutine %d: err=%v, want the shared cookie error", i, err)
		}
	}
	if a := accountByID(id); a.FailCount != 1 || a.Status != "enabled" {
		t.Fatalf("fail_count=%d status=%s, want 1 / enabled", a.FailCount, a.Status)
	}
}

// 去抓的那个请求中途 panic：等待者要拿到错误，不能拿到空 token 当成功、还写进缓存。
func TestXSRFFlightLeaderPanic(t *testing.T) {
	old := fetchAppTokensFn
	t.Cleanup(func() { fetchAppTokensFn = old })
	const ck = "SAPISID=sf-panic-test; SID=1"
	invalidateXSRF(ck)
	t.Cleanup(func() { invalidateXSRF(ck) })

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	fetchAppTokensFn = func(string, int, string) (xsrfEntry, error) {
		started <- struct{}{}
		<-release
		panic("boom")
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() { _ = recover() }()
		_, _ = getXSRF(ck, 0, "")
	}()
	<-started
	var waiterTok string
	var waiterErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		waiterTok, waiterErr = getXSRF(ck, 0, "")
	}()
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()

	if waiterErr == nil {
		t.Fatalf("waiter got (%q, nil) after the leader panicked", waiterTok)
	}
	xsrfMu.Lock()
	_, cached := xsrfCache[xsrfKey(ck, 0)]
	xsrfMu.Unlock()
	if cached {
		t.Fatal("an empty entry was cached after the leader panicked")
	}
}
