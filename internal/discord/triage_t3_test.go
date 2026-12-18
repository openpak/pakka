package discord

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pakka/internal/agy"
)

type fetchingTriageReplier struct {
	fakeTriageReplier
	msgAtts     map[string][]AttachmentInfo
	channelAtts map[string][]AttachmentInfo
}

func (f *fetchingTriageReplier) FetchMessageAttachments(channelID, messageID string) ([]AttachmentInfo, error) {
	return f.msgAtts[channelID+"/"+messageID], nil
}

func (f *fetchingTriageReplier) FetchChannelAttachments(channelID string, _ int) ([]AttachmentInfo, error) {
	return f.channelAtts[channelID], nil
}

func TestTriageT3ForwardsSubjectFreshImagesAndRetainsDelivery(t *testing.T) {
	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotPayload)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"deliveryId":"del-123"}`))
	}))
	defer srv.Close()

	rep := &fetchingTriageReplier{
		msgAtts: map[string][]AttachmentInfo{
			"bug-ch/m700": {
				{Filename: "crash.png", URL: "https://cdn.discordapp.com/attachments/1/2/crash.png?ex=fresh", ContentType: "image/png", Size: 1234},
				{Filename: "trace.log", URL: "https://cdn.discordapp.com/attachments/1/2/trace.log", ContentType: "text/plain", Size: 400},
				{Filename: "bad.png", URL: "https://evil.example/bad.png", ContentType: "image/png", Size: 50},
			},
		},
	}
	model := &fakeTriageModel{
		replies: []agy.Message{{
			Role:    agy.RoleAssistant,
			Content: `{"action":"valid_bug","valid":true,"reply":"Flagged.","staff_summary":"eShop search skips keyboard"}`,
		}},
	}
	tm := NewTriageMonitor(TriageOptions{
		Model:         model,
		BugChannel:    "bug-ch",
		AlertsChannel: "alerts-ch",
		Replier:       rep,
		T3:            NewWebhookT3Trigger(srv.URL, "sec"),
	})

	_, replied := tm.Process(context.Background(), Incoming{
		AuthorID:   "u1",
		AuthorName: "alice",
		GuildID:    "g1",
		ChannelID:  "bug-ch",
		MessageID:  "m700",
		Content:    "Selecting search in Switch eShop does not open keyboard",
		Attachments: []AttachmentInfo{
			{Filename: "crash.png", URL: "https://cdn.discordapp.com/attachments/1/2/crash.png?ex=stale", ContentType: "image/png", Size: 1234},
		},
	})
	if !replied {
		t.Fatal("expected triage reply")
	}

	var reportID string
	for id := range tm.bugs {
		reportID = id
	}
	if reportID == "" {
		t.Fatal("expected stored bug report")
	}

	msg := tm.ActBugReport(context.Background(), "t3", reportID, "staff-1")
	if !strings.Contains(msg, "Opened a new T3 Code thread") {
		t.Fatalf("unexpected ActBugReport reply: %q", msg)
	}
	if gotPayload["subject"] != "eShop search skips keyboard" {
		t.Fatalf("expected subject, got %v", gotPayload["subject"])
	}
	if gotPayload["delivery_key"] != reportID {
		t.Fatalf("expected delivery_key=%q, got %v", reportID, gotPayload["delivery_key"])
	}
	imgs, _ := gotPayload["images"].([]any)
	if len(imgs) != 1 {
		t.Fatalf("expected exactly 1 allowed image, got %+v", gotPayload["images"])
	}
	img0 := imgs[0].(map[string]any)
	if img0["url"] != "https://cdn.discordapp.com/attachments/1/2/crash.png?ex=fresh" {
		t.Fatalf("expected refreshed CDN url, got %v", img0["url"])
	}
	stored := tm.bugs[reportID]
	if stored.T3DeliveryID != "del-123" {
		t.Fatalf("expected T3DeliveryID=del-123, got %q", stored.T3DeliveryID)
	}
	if len(rep.updates) != 1 || !strings.Contains(rep.updates[0].content, "delivery `del-123`") {
		t.Fatalf("expected card update with delivery id, got %+v", rep.updates)
	}

	updated, ok := tm.RecordT3Thread(reportID, "thread-xyz", "t3-thread://v2/env/thread-xyz", "")
	if !ok || updated.T3ThreadID != "thread-xyz" || updated.T3ThreadURL != "t3-thread://v2/env/thread-xyz" {
		t.Fatalf("RecordT3Thread failed: ok=%v rep=%+v", ok, updated)
	}
	if len(rep.updates) != 2 || !strings.Contains(rep.updates[1].content, "thread-xyz") {
		t.Fatalf("expected card update with thread id, got %+v", rep.updates)
	}

	staffBefore := len(rep.staff)
	if _, err := tm.PostT3Followup(reportID, "Can you confirm firmware version?"); err != nil {
		t.Fatalf("PostT3Followup failed: %v", err)
	}
	if len(rep.staff) != staffBefore+1 {
		t.Fatalf("expected staff follow-up post, got %d", len(rep.staff))
	}
	if rep.staff[staffBefore].channelID != "alerts-ch" || !strings.Contains(rep.staff[staffBefore].content, "staff-only") {
		t.Fatalf("follow-up must target alerts-ch and be marked staff-only, got %+v", rep.staff[staffBefore])
	}
}

func TestTriageTicketT3FollowupAndReuse(t *testing.T) {
	var openPayloads []map[string]any
	openSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		openPayloads = append(openPayloads, p)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"deliveryId":"del-open-1","threadId":"thr-42"}`))
	}))
	defer openSrv.Close()

	var fuPayloads []map[string]any
	fuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		fuPayloads = append(fuPayloads, p)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"deliveryId":"del-fu-1"}`))
	}))
	defer fuSrv.Close()

	rep := &fetchingTriageReplier{
		channelAtts: map[string][]AttachmentInfo{
			"ticket-thread-1": {
				{Filename: "shot2.webp", URL: "https://media.discordapp.net/attachments/1/2/shot2.webp", ContentType: "image/webp", Size: 500},
				{Filename: "shot1.png", URL: "https://cdn.discordapp.com/attachments/1/2/shot1.png", ContentType: "image/png", Size: 600},
			},
		},
	}
	model := &fakeTriageModel{
		replies: []agy.Message{{
			Role:    agy.RoleAssistant,
			Content: `{"verdict":"bug","valid":true,"staff_summary":"Login loops on Switch","analysis":"Checked auth logs.","suggested_reply":"Thanks!"}`,
		}},
	}
	tm := NewTriageMonitor(TriageOptions{
		Model:          model,
		AlertsChannel:  "alerts-ch",
		TicketsEnabled: true,
		Replier:        rep,
		T3:             NewWebhookT3Trigger(openSrv.URL, "sec").WithFollowupURL(fuSrv.URL),
	})

	_, posted := tm.ProcessTicket(context.Background(), TicketTriageInput{
		TicketID:       77,
		Subject:        "Switch login loop",
		Category:       "bug",
		Source:         "web",
		AuthorID:       "acc-7",
		AuthorName:     "bob",
		Body:           "Stuck on login screen",
		AttachmentName: "shot1.png",
		ThreadID:       "ticket-thread-1",
		AdminURL:       "https://openpak.org/admin/tickets/77",
	})
	if !posted {
		t.Fatal("expected ProcessTicket to post triage card")
	}

	var openID string
	for id := range tm.bugs {
		openID = id
	}

	// !t3 reuses the existing open card and forwards both refreshed images.
	msg := tm.TriggerManualTicketT3(context.Background(), TicketTriageInput{
		TicketID:        77,
		Subject:         "Switch login loop",
		Category:        "bug",
		ThreadID:        "ticket-thread-1",
		AttachmentNames: []string{"shot1.png", "shot2.webp"},
	}, "staff-2", "")
	if !strings.Contains(msg, "Opened a new T3 Code thread") || !strings.Contains(msg, openID) {
		t.Fatalf("expected reuse of %s, got %q", openID, msg)
	}
	if len(openPayloads) != 1 || len(tm.bugs) != 1 {
		t.Fatalf("expected 1 open payload and 1 stored report, got %d / %d", len(openPayloads), len(tm.bugs))
	}
	if openPayloads[0]["subject"] != "Switch login loop" {
		t.Fatalf("unexpected subject: %v", openPayloads[0]["subject"])
	}
	if imgs, _ := openPayloads[0]["images"].([]any); len(imgs) != 2 {
		t.Fatalf("expected 2 images, got %+v", openPayloads[0]["images"])
	}
	if tm.bugs[openID].T3ThreadID != "thr-42" || tm.bugs[openID].T3DeliveryID != "del-open-1" {
		t.Fatalf("expected stored T3 IDs, got %+v", tm.bugs[openID])
	}

	// Empty !t3 does not duplicate.
	hint := tm.TriggerManualTicketT3(context.Background(), TicketTriageInput{TicketID: 77, ThreadID: "ticket-thread-1"}, "staff-2", "")
	if !strings.Contains(hint, "already open") || len(openPayloads) != 1 || len(fuPayloads) != 0 {
		t.Fatalf("expected already-open hint, got %q open=%d fu=%d", hint, len(openPayloads), len(fuPayloads))
	}

	// Follow-up !t3 with note and image routes to followupURL with bug_report_followup.
	fuMsg := tm.TriggerManualTicketT3(context.Background(), TicketTriageInput{
		TicketID: 77,
		ThreadID: "ticket-thread-1",
		Attachments: []AttachmentInfo{
			{Filename: "shot3.png", URL: "https://cdn.discordapp.com/attachments/1/2/shot3.png", ContentType: "image/png", Size: 300},
		},
	}, "staff-2", "User attached new screenshot on FW 19.0.1")
	if !strings.Contains(fuMsg, "Sent follow-up") || len(fuPayloads) != 1 {
		t.Fatalf("expected follow-up sent, got %q fu=%d", fuMsg, len(fuPayloads))
	}
	fp := fuPayloads[0]
	if fp["event"] != "bug_report_followup" || fp["report_id"] != openID || fp["t3_thread_id"] != "thr-42" || fp["delivery_key"] != fp["followup_id"] {
		t.Fatalf("unexpected follow-up payload: %+v", fp)
	}
	if imgs, _ := fp["images"].([]any); len(imgs) != 1 {
		t.Fatalf("expected 1 follow-up image, got %+v", fp["images"])
	}
	if dets, _ := fp["attachment_details"].([]any); len(dets) != 1 {
		t.Fatalf("expected 1 follow-up attachment_details item, got %+v", fp["attachment_details"])
	}

	// Staff follow-up callback posts to private ticket-thread-1.
	staffBefore := len(rep.staff)
	if _, err := tm.PostT3Followup(openID, "Ask user whether DNS is set to auto."); err != nil {
		t.Fatalf("PostT3Followup failed: %v", err)
	}
	if rep.staff[staffBefore].channelID != "ticket-thread-1" {
		t.Fatalf("expected ticket-thread-1, got %q", rep.staff[staffBefore].channelID)
	}
}
