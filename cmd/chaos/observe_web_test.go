package main

import (
	"bufio"
	"net/http"
	"testing"
	"time"
)

func TestDashboardResumesAfterLastEvent(t *testing.T) {
	url, publish, closeDashboard, err := startReplayDashboard()
	if err != nil {
		t.Fatal(err)
	}
	defer closeDashboard()
	client := http.Client{Timeout: 3 * time.Second}
	readFirstID := func(after string) string {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, url+"/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Last-Event-ID", after)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("unexpected stream status: %d", response.StatusCode)
		}
		scanner := bufio.NewScanner(response.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if len(line) > 4 && line[:4] == "id: " {
				return line[4:]
			}
		}
		t.Fatalf("stream ended before an event: %v", scanner.Err())
		return ""
	}
	publish(observation{Kind: "trial_started"})
	if first := readFirstID(""); first != "1" {
		t.Fatalf("first ID = %q", first)
	}
	publish(observation{Kind: "process_exit"})
	publish(observation{Kind: "process_restart"})
	if resumed := readFirstID("1"); resumed != "2" {
		t.Fatalf("resumed ID = %q", resumed)
	}
}
