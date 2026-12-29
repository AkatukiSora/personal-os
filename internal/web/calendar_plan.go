package web

import (
	"strconv"
	"time"

	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
)

type planLink struct{ Text, URL string }

// planReason is one reason a calculation is incomplete or not made, with the
// places the person can enter what is missing.
type planReason struct {
	Text  string
	Links []planLink
}

// planView is how one calculation is shown: the times it produced, why it
// could not produce them, and the basis.
type planView struct {
	Status        string
	StatusDisplay uiStatusData
	Times         []valueRow
	Reasons       []planReason
	Basis         []string
}

func valueSourceText(source planningdomain.ValueSource) string {
	switch source {
	case planningdomain.ValueSourceOverride:
		return "予定別の指定"
	case planningdomain.ValueSourceRoute:
		return "登録経路"
	case planningdomain.ValueSourcePreference:
		return "本人の全体設定"
	case planningdomain.ValueSourceApplicationDefault:
		return "アプリ既定"
	case planningdomain.ValueSourceEventLocation:
		return "予定の場所"
	default:
		return "不明"
	}
}

func calculationReasonText(reason planningdomain.CalculationReason) string {
	switch reason {
	case planningdomain.ReasonCancelled:
		return "予定が取り消されています"
	case planningdomain.ReasonProviderUnconfirmed:
		return "提供元で仮予定のままです"
	case planningdomain.ReasonAttendanceUnconfirmed:
		return "出欠が未回答または不明です"
	case planningdomain.ReasonAttendanceDeclined:
		return "辞退した予定です"
	case planningdomain.ReasonNotExpanded:
		return "繰り返し予定の元の定義で、個別の発生分ではありません"
	case planningdomain.ReasonAllDay:
		return "終日の予定です（開始時刻がないため計算しません）"
	case planningdomain.ReasonMissingTime:
		return "開始・終了の時刻を確認できません"
	case planningdomain.ReasonEnded:
		return "すでに終了しています"
	case planningdomain.ReasonTravelUnknown:
		return "移動時間が不明です"
	case planningdomain.ReasonOriginUnknown:
		return "出発地が不明です"
	default:
		return string(reason)
	}
}

// instantText shows a calculated time in the display timezone with its UTC
// offset, and says so when it has already passed instead of moving it to now.
func instantText(value *time.Time, calculatedAt time.Time) string {
	if value == nil {
		return "未確定"
	}
	text := value.Format(offsetLayout)
	if value.Before(calculatedAt) {
		text += "（すでに過ぎた時刻です）"
	}
	return text
}

func minutesBasis(label string, minutes planningdomain.ResolvedMinutes) string {
	return label + " " + strconv.Itoa(int(minutes.Value)) + " 分（" + valueSourceText(minutes.Source) + "）"
}

func aliasBasis(label, whenMissing string, alias planningdomain.ResolvedAlias) string {
	if alias.Value == nil {
		return label + ": 不明（" + whenMissing + "）"
	}
	return label + ": " + *alias.Value + "（" + valueSourceText(alias.Source) + "）"
}

// planBasis lists what the calculation used and where each value came from.
func planBasis(result planningdomain.CalculationResult) []string {
	basis := []string{"算式: 到着目標 − 移動 − 余裕 = 出発、出発 − 準備 = 準備開始"}
	if !result.TravelRequired {
		basis[0] = "算式: 到着目標 − 余裕 − 準備 = 準備開始（本人指定：移動不要のため出発はありません）"
	}
	basis = append(basis, minutesBasis("準備", result.PreparationMinutes), minutesBasis("余裕", result.MarginMinutes), minutesBasis("到着の前倒し", result.ArrivalAdvance))
	if result.ArrivalAdvance.Value > 0 {
		basis = append(basis, "到着の前倒し（予定開始より早く着く）と余裕は別の意味で、両方を引いています。")
	}
	if result.TravelRequired {
		if result.TravelMinutes == nil {
			basis = append(basis, "移動: 不明")
		} else {
			basis = append(basis, minutesBasis("移動", *result.TravelMinutes))
		}
		switch origin := result.Origin; {
		case origin.Value != nil && origin.Source == planningdomain.ValueSourcePreference:
			basis = append(basis, "出発地: "+*origin.Value+"（本人設定の出発地を仮定。予定別の指定があればそちらが優先されます）")
		case origin.Value == nil && origin.Source == planningdomain.ValueSourceOverride:
			basis = append(basis, "出発地: 不明（この予定で不明に固定）")
		default:
			basis = append(basis, aliasBasis("出発地", "普段の出発地が未設定", origin))
		}
		basis = append(basis, aliasBasis("目的地", "予定に場所がありません", result.Destination))
		if result.Transport.Value == nil {
			basis = append(basis, "移動手段: 未指定")
		} else {
			basis = append(basis, "移動手段: "+string(*result.Transport.Value)+"（"+valueSourceText(result.Transport.Source)+"）")
		}
		switch {
		case result.Route != nil:
			basis = append(basis, "登録経路（版 "+strconv.FormatInt(result.Route.Revision, 10)+"）を適用しています。")
		case result.TravelMinutes != nil && result.TravelMinutes.Source == planningdomain.ValueSourcePreference && result.Origin.Value != nil && result.Destination.Value != nil:
			basis = append(basis, "登録経路なし・本人の既定移動時間を使っています。")
		}
	} else {
		basis = append(basis, "移動: 本人指定：移動不要")
	}
	if result.EventTimezone != nil && *result.EventTimezone != result.DisplayTimezone {
		basis = append(basis, "予定の元 timezone: "+*result.EventTimezone)
	}
	return append(basis, "出欠は Calendar 上の自分の応答で、ログイン本人の出席を示すものではありません。")
}

// describePlan turns one calculation into its screen form. editURL is where
// the missing values are entered.
func describePlan(planned planningapplication.PlannedOccurrence, editURL string) planView {
	result := planned.Calculation
	var view planView
	if result.Status == planningdomain.CalculationIneligible {
		view.Status = "逆算の対象外です"
		view.StatusDisplay = uiStatus(uiStatusExcluded, view.Status)
		for _, reason := range result.Reasons {
			view.Reasons = append(view.Reasons, planReason{Text: calculationReasonText(reason)})
		}
		return view
	}
	view.Status = "逆算できます（保存済みの入力による計算です。予定が今も有効かは「状態」を確認してください）"
	if result.Status == planningdomain.CalculationNeedsInput {
		view.Status = "入力が足りないため、準備開始と出発の時刻は出せません（到着目標だけ表示します）"
		for _, reason := range result.Reasons {
			entered := planReason{Text: calculationReasonText(reason)}
			switch reason {
			case planningdomain.ReasonTravelUnknown:
				entered.Links = []planLink{{Text: "この予定の移動時間を入力", URL: editURL}, {Text: "登録経路・既定の移動時間を設定", URL: "/settings/planning"}}
			case planningdomain.ReasonOriginUnknown:
				entered.Links = []planLink{{Text: "この予定の出発地を指定", URL: editURL}, {Text: "普段の出発地を設定", URL: "/settings/planning"}}
			}
			view.Reasons = append(view.Reasons, entered)
		}
	}
	kind := uiStatusUnknown
	switch result.Status {
	case planningdomain.CalculationReady:
		kind = uiStatusConfirmed
	case planningdomain.CalculationNeedsInput:
		kind = uiStatusUnknown
	}
	view.StatusDisplay = uiStatus(kind, view.Status)
	started := ""
	if result.EventStart.Before(result.CalculatedAt) {
		started = "（開始済み）"
	}
	departure := "なし（本人指定：移動不要）"
	if result.TravelRequired {
		departure = instantText(result.Departure, result.CalculatedAt)
	}
	view.Times = []valueRow{
		{Label: "準備開始", Text: instantText(result.PreparationStart, result.CalculatedAt)},
		{Label: "出発", Text: departure},
		{Label: "到着目標", Text: instantText(result.ArrivalTarget, result.CalculatedAt)},
		{Label: "予定の開始", Text: result.EventStart.Format(offsetLayout) + started},
		{Label: "計算時刻", Text: result.CalculatedAt.Format(offsetLayout) + "（表示 timezone: " + result.DisplayTimezone + "）"},
	}
	view.Basis = planBasis(result)
	if result.Status == planningdomain.CalculationReady && result.EventStart != nil {
		preparationZero := result.PreparationStart != nil && !result.PreparationStart.Before(*result.EventStart)
		departureZero := result.TravelRequired && result.Departure != nil && !result.Departure.Before(*result.EventStart)
		switch {
		case preparationZero && departureZero:
			view.Reasons = append(view.Reasons, planReason{Text: "開始前の通知時間なし（準備・出発）"})
		case preparationZero:
			view.Reasons = append(view.Reasons, planReason{Text: "開始前の通知時間なし（準備）"})
		case departureZero:
			view.Reasons = append(view.Reasons, planReason{Text: "開始前の通知時間なし（出発）"})
		}
		if preparationZero && !result.TravelRequired {
			view.Reasons = append(view.Reasons, planReason{Text: "予定開始の通知は残ります。"})
		}
	}
	return view
}
