package web

import (
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	notificationapplication "github.com/AkatukiSora/personal-os/internal/notification/application"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	"github.com/google/uuid"
	"github.com/gorilla/csrf"
)

type notificationActionForm struct {
	Action string
	Label  string
}

type notificationCard struct {
	ID                    string
	Summary               string
	Stage                 string
	PlanState             string
	BlockedReason         string
	DeliveryState         string
	DeliveryResult        string
	Response              string
	DueAt                 string
	ExpiresAt             string
	LastAttempt           string
	NextAttempt           string
	ZeroWindowExplanation string
	AttemptCount          int32
	Sequence              int32
	PlanRevision          int64
	ResponseRevision      int64
	Actions               []notificationActionForm
}

type notificationsPageData struct {
	Shell           pageShell
	Authenticated   bool
	CSRFField       template.HTML
	Cards           []notificationCard
	Alert           uiAlertData
	HasAlert        bool
	ControlRevision int64
	Paused          bool
	DeliveryEnabled bool
	RestoreMode     bool
	CanResume       bool
	ScanStale       bool
	ControlText     string
	ScanText        string
	NextURL         string
}

func (s *server) notificationsPage(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.notifications == nil {
		http.Error(w, "notifications unavailable", http.StatusServiceUnavailable)
		return
	}
	cursor, err := notificationCursorFromURL(r.URL.Query())
	if err != nil {
		http.Error(w, "invalid notification cursor", http.StatusBadRequest)
		return
	}
	page, err := s.notifications.Page(r.Context(), cursor)
	if err != nil {
		writeNotificationFailure(w, err)
		return
	}
	location := time.UTC
	if s.calendarScreens != nil {
		preferences, err := s.calendarScreens.Preferences(r.Context())
		if err != nil {
			http.Error(w, "notification service unavailable", http.StatusServiceUnavailable)
			return
		}
		location, err = time.LoadLocation(preferences.DisplayTimezone)
		if err != nil {
			http.Error(w, "notification service unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	formatTime := func(value *time.Time) string { return notificationTimeIn(value, location) }
	data := notificationsPageData{
		Shell: s.uiShell("通知", "notifications", true), Authenticated: true,
		CSRFField: csrf.TemplateField(r), ControlRevision: page.Control.Revision,
		Paused: page.Control.Paused, DeliveryEnabled: s.deliveryEnabled, RestoreMode: s.restoreMode,
		CanResume:   s.deliveryEnabled && !s.restoreMode,
		ControlText: "走査は稼働中",
	}
	if page.Control.Paused {
		data.ControlText = "全体停止中"
	}
	if !s.deliveryEnabled {
		data.ControlText += "。配送設定は無効です"
	}
	if s.restoreMode {
		data.ControlText += "。復元後の安全停止中です"
	}
	if page.ScanHasMore {
		data.ScanText = "走査は未完了です。前回の全周回完了: " + formatTime(page.LastScanCompletedAt)
	} else if page.LastScanResult == "never" {
		data.ScanText = "走査完了記録はありません"
	} else if page.LastScanResult == "failed" {
		data.ScanText = "最後の走査は失敗しました。完了時刻: " + formatTime(page.LastScanCompletedAt)
	} else {
		data.ScanText = "最後の全周回完了: " + formatTime(page.LastScanCompletedAt)
	}
	data.ScanStale = page.LastScanCompletedAt != nil && !s.clock.Now().Before(page.LastScanCompletedAt.Add(60*time.Second))
	for _, row := range page.Rows {
		data.Cards = append(data.Cards, notificationCardFromRow(row, location, page.AsOf))
	}
	if page.Next != nil {
		data.NextURL = "/notifications?after=" + url.QueryEscape(encodeNotificationCursor(*page.Next))
	}
	renderNotifications(w, http.StatusOK, data)
}

func (s *server) notificationResponse(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.notifications == nil {
		http.Error(w, "notifications unavailable", http.StatusServiceUnavailable)
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || id.String() != r.PathValue("id") {
		http.Error(w, "invalid notification ID", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid notification response", http.StatusBadRequest)
		return
	}
	actionText, ok := singleFormValue(r.PostForm, "action")
	if !ok {
		http.Error(w, "invalid notification response", http.StatusBadRequest)
		return
	}
	responseRevision, ok := parseFormInt64(r.PostForm, "expected_response_revision", 0)
	if !ok {
		http.Error(w, "invalid notification response", http.StatusBadRequest)
		return
	}
	planRevision, ok := parseFormInt64(r.PostForm, "expected_plan_revision", 1)
	if !ok {
		http.Error(w, "invalid notification response", http.StatusBadRequest)
		return
	}
	sequence64, ok := parseFormInt64(r.PostForm, "expected_delivery_sequence", 0)
	if !ok || sequence64 > int64(^uint32(0)>>1) {
		http.Error(w, "invalid notification response", http.StatusBadRequest)
		return
	}
	action := notificationdomain.Action(actionText)
	if action != notificationdomain.ActionSeen && action != notificationdomain.ActionPreparing && action != notificationdomain.ActionDeparted &&
		action != notificationdomain.ActionSkip && action != notificationdomain.ActionSnooze {
		http.Error(w, "invalid notification response", http.StatusBadRequest)
		return
	}
	_, err = s.notifications.ApplyAction(r.Context(), notificationapplication.ActionRequest{
		NotificationID: id, Action: action, ExpectedResponseRevision: responseRevision,
		ExpectedPlanRevision: planRevision, ExpectedDeliverySequence: int32(sequence64),
	})
	if err != nil {
		writeNotificationFailure(w, err)
		return
	}
	http.Redirect(w, r, "/notifications", http.StatusSeeOther)
}

func (s *server) pauseNotifications(w http.ResponseWriter, r *http.Request) {
	s.setNotificationPause(w, r, true)
}

func (s *server) resumeNotifications(w http.ResponseWriter, r *http.Request) {
	s.setNotificationPause(w, r, false)
}

func (s *server) setNotificationPause(w http.ResponseWriter, r *http.Request, paused bool) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.notifications == nil {
		http.Error(w, "notifications unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid notification control", http.StatusBadRequest)
		return
	}
	revision, ok := parseFormInt64(r.PostForm, "expected_control_revision", 1)
	if !ok {
		http.Error(w, "invalid notification control", http.StatusBadRequest)
		return
	}
	confirm := false
	if !paused {
		value, exists := singleFormValue(r.PostForm, "confirm")
		if !exists || value != "yes" {
			http.Error(w, "invalid notification control", http.StatusBadRequest)
			return
		}
		confirm = true
	}
	var err error
	if paused {
		_, err = s.notifications.Pause(r.Context(), revision)
	} else {
		_, err = s.notifications.Resume(r.Context(), revision, confirm)
	}
	if err != nil {
		writeNotificationFailure(w, err)
		return
	}
	http.Redirect(w, r, "/notifications", http.StatusSeeOther)
}

// Contract: notification cards use the same row-to-view mapping in production and fixtures.
// Why: representative accessibility pages must exercise real state and action eligibility.
// Risk: divergent fixture mapping can hide a production rendering regression.
func notificationCardFromRow(row notificationapplication.NotificationRow, location *time.Location, asOf time.Time) notificationCard {
	card := notificationCard{
		ID: row.Notification.ID.String(), Summary: row.Summary,
		Stage:          notificationStageLabel(row.Notification.Stage),
		PlanState:      notificationPlanLabel(row.Notification.State),
		BlockedReason:  notificationBlockedLabel(row.Notification.BlockedReason),
		DeliveryState:  notificationDeliveryLabel(row.Delivery.State, row.Delivery.ExpiresAt, asOf),
		DeliveryResult: notificationResultLabel(row.Delivery.LastResult),
		Response:       notificationResponseLabel(row.Notification.Response),
		DueAt:          notificationTimeIn(&row.Delivery.DueAt, location),
		ExpiresAt:      notificationTimeIn(&row.Delivery.ExpiresAt, location),
		AttemptCount:   row.Delivery.AttemptCount, Sequence: row.Delivery.Sequence,
		PlanRevision: row.Notification.PlanRevision, ResponseRevision: row.Notification.ResponseRevision,
	}
	if row.Delivery.FinishedAt != nil {
		card.LastAttempt = notificationTimeIn(row.Delivery.FinishedAt, location)
	} else {
		card.LastAttempt = notificationTimeIn(row.Delivery.StartedAt, location)
	}
	card.NextAttempt = notificationTimeIn(row.Delivery.NextAttemptAt, location)
	card.ZeroWindowExplanation = notificationZeroWindowExplanation(row.CurrentPlan.ZeroWindowStages)
	if (row.Notification.State == notificationdomain.PlanActive || row.Notification.State == notificationdomain.PlanBlocked) &&
		row.Notification.Response == notificationdomain.ResponseNone && !row.Notification.RestoreSuppressed {
		card.Actions = append(card.Actions, notificationActionForm{Action: string(notificationdomain.ActionSeen), Label: "見た"})
		if row.Notification.State == notificationdomain.PlanActive {
			if row.Notification.Stage == notificationdomain.StagePreparation {
				card.Actions = append(card.Actions, notificationActionForm{Action: string(notificationdomain.ActionPreparing), Label: "準備を始めた"})
			}
			if row.Notification.Stage == notificationdomain.StageDeparture && row.CurrentPlan.TravelRequired {
				card.Actions = append(card.Actions, notificationActionForm{Action: string(notificationdomain.ActionDeparted), Label: "出発した"})
			}
		}
		card.Actions = append(card.Actions, notificationActionForm{Action: string(notificationdomain.ActionSkip), Label: "今回は通知不要"})
		if row.Notification.State == notificationdomain.PlanActive && row.Notification.SnoozeSequence < 10 &&
			(row.Delivery.State == notificationdomain.DeliveryPending || row.Delivery.State == notificationdomain.DeliveryRetryWait ||
				row.Delivery.State == notificationdomain.DeliveryDelivered) &&
			row.CurrentPlan.EventStart != nil && asOf.Add(10*time.Minute).Before(*row.CurrentPlan.EventStart) {
			card.Actions = append(card.Actions, notificationActionForm{Action: string(notificationdomain.ActionSnooze), Label: "10分後"})
		}
	}
	return card
}

func notificationZeroWindowExplanation(stages []notificationdomain.Stage) string {
	preparation, departure := false, false
	for _, stage := range stages {
		preparation = preparation || stage == notificationdomain.StagePreparation
		departure = departure || stage == notificationdomain.StageDeparture
	}
	switch {
	case preparation && departure:
		return "開始前の通知時間なし（準備・出発）"
	case preparation:
		return "開始前の通知時間なし（準備）"
	case departure:
		return "開始前の通知時間なし（出発）"
	default:
		return ""
	}
}

func renderNotifications(w http.ResponseWriter, status int, data notificationsPageData) {
	data.Shell.Title = "Personal OS — 通知"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = notificationsTemplate.ExecuteTemplate(w, "notifications", data)
}

func writeNotificationFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, notificationdomain.ErrInvalid):
		http.Error(w, "invalid notification request", http.StatusBadRequest)
	case errors.Is(err, notificationdomain.ErrNotFound):
		http.Error(w, "notification not found", http.StatusNotFound)
	case errors.Is(err, notificationdomain.ErrConflict):
		http.Error(w, "notification state conflict", http.StatusConflict)
	default:
		http.Error(w, "notification service unavailable", http.StatusServiceUnavailable)
	}
}

func notificationCursorFromURL(query url.Values) (*notificationapplication.PageCursor, error) {
	if len(query) == 0 {
		return nil, nil
	}
	if len(query) != 1 || len(query["after"]) != 1 {
		return nil, notificationdomain.ErrInvalid
	}
	decoded, err := base64.RawURLEncoding.DecodeString(query.Get("after"))
	if err != nil {
		return nil, notificationdomain.ErrInvalid
	}
	parts := strings.Split(string(decoded), "|")
	if len(parts) != 3 {
		return nil, notificationdomain.ErrInvalid
	}
	priority, err := strconv.ParseInt(parts[0], 10, 32)
	if err != nil || strconv.FormatInt(priority, 10) != parts[0] || priority < 0 || priority > 3 {
		return nil, notificationdomain.ErrInvalid
	}
	dueAt, err := time.Parse(time.RFC3339Nano, parts[1])
	if err != nil || dueAt.Format(time.RFC3339Nano) != parts[1] {
		return nil, notificationdomain.ErrInvalid
	}
	id, err := uuid.Parse(parts[2])
	if err != nil || id.String() != parts[2] {
		return nil, notificationdomain.ErrInvalid
	}
	cursor := &notificationapplication.PageCursor{Priority: int32(priority), DueAt: dueAt.UTC(), NotificationID: id}
	if encodeNotificationCursor(*cursor) != query.Get("after") {
		return nil, notificationdomain.ErrInvalid
	}
	return cursor, nil
}

func encodeNotificationCursor(cursor notificationapplication.PageCursor) string {
	value := fmt.Sprintf("%d|%s|%s", cursor.Priority, cursor.DueAt.UTC().Format(time.RFC3339Nano), cursor.NotificationID.String())
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func singleFormValue(form url.Values, name string) (string, bool) {
	values, exists := form[name]
	if !exists || len(values) != 1 || values[0] == "" {
		return "", false
	}
	return values[0], true
}

func parseFormInt64(form url.Values, name string, minimum int64) (int64, bool) {
	text, ok := singleFormValue(form, name)
	if !ok {
		return 0, false
	}
	value, err := strconv.ParseInt(text, 10, 64)
	return value, err == nil && value >= minimum && strconv.FormatInt(value, 10) == text
}

func notificationTime(value *time.Time) string {
	return notificationTimeIn(value, time.UTC)
}

func notificationTimeIn(value *time.Time, location *time.Location) string {
	if value == nil {
		return "なし"
	}
	return value.In(location).Format("2006-01-02 15:04 -0700")
}

func notificationStageLabel(stage notificationdomain.Stage) string {
	switch stage {
	case notificationdomain.StagePreparation:
		return "準備"
	case notificationdomain.StageDeparture:
		return "出発"
	case notificationdomain.StageEventStart:
		return "予定開始"
	default:
		return "不明"
	}
}

func notificationPlanLabel(state notificationdomain.PlanState) string {
	switch state {
	case notificationdomain.PlanActive:
		return "計算対象"
	case notificationdomain.PlanBlocked:
		return "計算保留"
	case notificationdomain.PlanCancelled:
		return "計算終了"
	default:
		return "不明"
	}
}

func notificationBlockedLabel(reason *notificationdomain.BlockedReason) string {
	if reason == nil {
		return ""
	}
	return string(*reason)
}

func notificationDeliveryLabel(state notificationdomain.DeliveryState, expiresAt, asOf time.Time) string {
	switch state {
	case notificationdomain.DeliveryPending:
		return "未配送"
	case notificationdomain.DeliverySending:
		return "処理中"
	case notificationdomain.DeliveryRetryWait:
		return "再試行待ち"
	case notificationdomain.DeliveryDelivered:
		return "配送済み"
	case notificationdomain.DeliveryUnknown:
		if !asOf.Before(expiresAt) {
			return "期限を過ぎた結果不明・再送なし"
		}
		return "結果不明・再送なし"
	case notificationdomain.DeliveryFailed:
		return "失敗"
	case notificationdomain.DeliveryExpired:
		return "期限切れ"
	case notificationdomain.DeliveryCancelled:
		return "取消済み"
	default:
		return "不明"
	}
}

func notificationResultLabel(result *notificationdomain.LastResult) string {
	if result == nil {
		return ""
	}
	return string(*result)
}

func notificationResponseLabel(response notificationdomain.Response) string {
	switch response {
	case notificationdomain.ResponseNone:
		return "未回答"
	case notificationdomain.ResponseSeen:
		return "見た"
	case notificationdomain.ResponsePreparing:
		return "準備を始めた"
	case notificationdomain.ResponseDeparted:
		return "出発した"
	case notificationdomain.ResponseSkip:
		return "今回は通知不要"
	default:
		return "不明"
	}
}
