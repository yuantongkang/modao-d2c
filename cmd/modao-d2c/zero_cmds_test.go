package main

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/modao"
)

func TestLoadDiffVersionDocsOverlapsDifferentReferences(t *testing.T) {
	var started sync.WaitGroup
	started.Add(2)
	release := make(chan struct{})
	load := func(ref string) (*modao.KiwiDoc, string, error) {
		started.Done()
		<-release
		return &modao.KiwiDoc{}, ref, nil
	}

	done := make(chan error, 1)
	go func() {
		oldDoc, fromLabel, newDoc, toLabel, err := loadDiffVersionDocs("prev", "latest", load)
		if err == nil && (oldDoc == nil || newDoc == nil || fromLabel != "prev" || toLabel != "latest") {
			err = fmt.Errorf("unexpected results: from=%q to=%q", fromLabel, toLabel)
		}
		done <- err
	}()

	allStarted := make(chan struct{})
	go func() {
		started.Wait()
		close(allStarted)
	}()
	select {
	case <-allStarted:
		close(release)
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("different version loads did not overlap")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLoadDiffVersionDocsReusesEquivalentCurrentReference(t *testing.T) {
	loadCalls := 0
	load := func(ref string) (*modao.KiwiDoc, string, error) {
		loadCalls++
		return &modao.KiwiDoc{}, ref, nil
	}
	oldDoc, fromLabel, newDoc, toLabel, err := loadDiffVersionDocs("current", "head", load)
	if err != nil {
		t.Fatal(err)
	}
	if loadCalls != 1 || oldDoc != newDoc || fromLabel != "current" || toLabel != "current" {
		t.Fatalf("equivalent refs loaded unnecessarily: calls=%d from=%q to=%q", loadCalls, fromLabel, toLabel)
	}
}

func benchmarkDiffVersionLoader() func(string) (*modao.KiwiDoc, string, error) {
	return func(ref string) (*modao.KiwiDoc, string, error) {
		time.Sleep(10 * time.Millisecond)
		return &modao.KiwiDoc{}, ref, nil
	}
}

func BenchmarkLoadDiffVersionDocs(b *testing.B) {
	load := benchmarkDiffVersionLoader()
	b.ResetTimer()
	for b.Loop() {
		if _, _, _, _, err := loadDiffVersionDocs("prev", "latest", load); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLoadDiffVersionDocsSequentialBaseline(b *testing.B) {
	load := benchmarkDiffVersionLoader()
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := load("prev"); err != nil {
			b.Fatal(err)
		}
		if _, _, err := load("latest"); err != nil {
			b.Fatal(err)
		}
	}
}
