package domain

import (
	"time"
	_ "time/tzdata"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/google/uuid"
)

type ValueSource string

const (
	ValueSourceUnknown            ValueSource = "unknown"
	ValueSourceOverride           ValueSource = "override"
	ValueSourcePreference         ValueSource = "preference"
	ValueSourceApplicationDefault ValueSource = "application_default"
	ValueSourceRoute              ValueSource = "route"
	ValueSourceEventLocation      ValueSource = "event_location"
)

type CalculationStatus string

const (
	CalculationReady      CalculationStatus = "ready"
	CalculationNeedsInput CalculationStatus = "needs_input"
	CalculationIneligible CalculationStatus = "ineligible"
)

type CandidateState string

const (
	CandidateAvailable CandidateState = "available"
	CandidateUnknown   CandidateState = "unknown"
	CandidateCancelled CandidateState = "cancelled"
)

type CalculationReason string

const (
	ReasonCancelled             CalculationReason = "cancelled"
	ReasonProviderUnconfirmed   CalculationReason = "provider_unconfirmed"
	ReasonAttendanceUnconfirmed CalculationReason = "attendance_unconfirmed"
	ReasonAttendanceDeclined    CalculationReason = "attendance_declined"
	ReasonNotExpanded           CalculationReason = "not_expanded"
	ReasonAllDay                CalculationReason = "all_day"
	ReasonMissingTime           CalculationReason = "missing_time"
	ReasonEnded                 CalculationReason = "ended"
	ReasonTravelUnknown         CalculationReason = "travel_unknown"
	ReasonOverrideReview        CalculationReason = "override_review_required"
)

type ResolvedMinutes struct {
	Value  Minutes
	Source ValueSource
}

type ResolvedAlias struct {
	Value  *string
	Source ValueSource
}

type ResolvedTransport struct {
	Value  *Transport
	Source ValueSource
}

type RouteReference struct {
	ID       uuid.UUID
	Revision int64
}

// CalculateInput carries prevalidated data; the caller resolves whether a saved override is applicable.
type CalculateInput struct {
	Occurrence             calendardomain.Occurrence
	Expanded               bool
	Now                    time.Time
	DisplayLocation        *time.Location
	Preferences            PreferenceValues
	Override               *OverrideValues
	OverrideReviewRequired bool
	OriginAlias            *string
	OriginSource           ValueSource
	Routes                 []Route
}

type CalculationResult struct {
	Status               CalculationStatus
	Candidate            CandidateState
	Reasons              []CalculationReason
	CalculatedAt         time.Time
	DisplayTimezone      string
	EventTimezone        *string
	EventStart           *time.Time
	ArrivalAdvance       ResolvedMinutes
	ArrivalTarget        *time.Time
	PreparationMinutes   ResolvedMinutes
	MarginMinutes        ResolvedMinutes
	TravelMinutes        *ResolvedMinutes
	TravelRequired       bool
	TravelRequiredSource ValueSource
	PreparationStart     *time.Time
	Departure            *time.Time
	Origin               ResolvedAlias
	Destination          ResolvedAlias
	Transport            ResolvedTransport
	Route                *RouteReference
}

// Calculate resolves the already-validated planning inputs and subtracts elapsed minutes from event instants.
// DisplayLocation must be loaded by the caller; this function performs no I/O and never consults source-success timestamps.
func Calculate(input CalculateInput) CalculationResult {
	occurrence := input.Occurrence
	candidate := CandidateAvailable
	if occurrence.ProviderStatus == calendardomain.ProviderCancelled {
		candidate = CandidateCancelled
	} else if occurrence.LookupState == calendardomain.LookupUnknown {
		candidate = CandidateUnknown
	}

	result := CalculationResult{
		Status:          CalculationReady,
		Candidate:       candidate,
		CalculatedAt:    input.Now.In(input.DisplayLocation),
		DisplayTimezone: input.DisplayLocation.String(),
		EventTimezone:   copyPointer(occurrence.TimeZone),
	}

	if candidate == CandidateCancelled {
		result.Status = CalculationIneligible
		result.Reasons = []CalculationReason{ReasonCancelled}
		return result
	}

	if occurrence.ProviderStatus != calendardomain.ProviderConfirmed {
		result.Reasons = append(result.Reasons, ReasonProviderUnconfirmed)
	}
	switch occurrence.SelfResponse {
	case calendardomain.ResponseAccepted, calendardomain.ResponseOrganizer:
	case calendardomain.ResponseDeclined:
		result.Reasons = append(result.Reasons, ReasonAttendanceDeclined)
	default:
		result.Reasons = append(result.Reasons, ReasonAttendanceUnconfirmed)
	}
	if !input.Expanded {
		result.Reasons = append(result.Reasons, ReasonNotExpanded)
	}
	if occurrence.StartDate != nil || occurrence.EndDate != nil {
		result.Reasons = append(result.Reasons, ReasonAllDay)
	} else if occurrence.StartAt == nil || occurrence.EndAt == nil {
		result.Reasons = append(result.Reasons, ReasonMissingTime)
	} else if !occurrence.EndAt.After(input.Now) {
		result.Reasons = append(result.Reasons, ReasonEnded)
	}
	if len(result.Reasons) != 0 {
		result.Status = CalculationIneligible
		return result
	}

	result.Origin = ResolvedAlias{Value: copyPointer(input.OriginAlias), Source: input.OriginSource}
	if result.Origin.Value == nil {
		result.Origin.Source = ValueSourceUnknown
	}
	if input.Override != nil && input.Override.DestinationAlias != nil {
		result.Destination = ResolvedAlias{Value: copyPointer(input.Override.DestinationAlias), Source: ValueSourceOverride}
	} else if occurrence.Location != nil {
		result.Destination = ResolvedAlias{Value: copyPointer(occurrence.Location), Source: ValueSourceEventLocation}
	} else {
		result.Destination.Source = ValueSourceUnknown
	}
	if input.Override != nil && input.Override.Transport != nil {
		result.Transport = ResolvedTransport{Value: copyPointer(input.Override.Transport), Source: ValueSourceOverride}
	} else if input.Preferences.Transport != nil {
		result.Transport = ResolvedTransport{Value: copyPointer(input.Preferences.Transport), Source: ValueSourcePreference}
	} else {
		result.Transport.Source = ValueSourceUnknown
	}

	result.PreparationMinutes = ResolvedMinutes{Value: 30, Source: ValueSourceApplicationDefault}
	if input.Preferences.PreparationMinutes != nil {
		result.PreparationMinutes = ResolvedMinutes{Value: *input.Preferences.PreparationMinutes, Source: ValueSourcePreference}
	}
	if input.Override != nil && input.Override.PreparationMinutes != nil {
		result.PreparationMinutes = ResolvedMinutes{Value: *input.Override.PreparationMinutes, Source: ValueSourceOverride}
	}

	result.MarginMinutes = ResolvedMinutes{Value: 15, Source: ValueSourceApplicationDefault}
	if input.Preferences.MarginMinutes != nil {
		result.MarginMinutes = ResolvedMinutes{Value: *input.Preferences.MarginMinutes, Source: ValueSourcePreference}
	}
	if input.Override != nil && input.Override.MarginMinutes != nil {
		result.MarginMinutes = ResolvedMinutes{Value: *input.Override.MarginMinutes, Source: ValueSourceOverride}
	}

	result.ArrivalAdvance = ResolvedMinutes{Source: ValueSourceApplicationDefault}
	if input.Override != nil && input.Override.ArrivalAdvanceMinutes != nil {
		result.ArrivalAdvance = ResolvedMinutes{Value: *input.Override.ArrivalAdvanceMinutes, Source: ValueSourceOverride}
	}

	result.TravelRequired = true
	result.TravelRequiredSource = ValueSourceApplicationDefault
	if input.Override != nil && input.Override.TravelRequired != nil {
		result.TravelRequired = *input.Override.TravelRequired
		result.TravelRequiredSource = ValueSourceOverride
	}

	if result.TravelRequired {
		if input.Override != nil && input.Override.TravelMinutes != nil {
			result.TravelMinutes = &ResolvedMinutes{Value: *input.Override.TravelMinutes, Source: ValueSourceOverride}
		} else if result.Origin.Value != nil && result.Destination.Value != nil && result.Transport.Value != nil {
			for _, route := range input.Routes {
				if route.Values.OriginAlias == *result.Origin.Value &&
					route.Values.DestinationAlias == *result.Destination.Value &&
					route.Values.Transport == *result.Transport.Value {
					result.TravelMinutes = &ResolvedMinutes{Value: route.Values.TravelMinutes, Source: ValueSourceRoute}
					result.Route = &RouteReference{ID: route.ID, Revision: route.Revision}
					break
				}
			}
			if result.TravelMinutes == nil && input.Preferences.TravelMinutes != nil {
				result.TravelMinutes = &ResolvedMinutes{Value: *input.Preferences.TravelMinutes, Source: ValueSourcePreference}
			}
		} else if input.Preferences.TravelMinutes != nil {
			result.TravelMinutes = &ResolvedMinutes{Value: *input.Preferences.TravelMinutes, Source: ValueSourcePreference}
		}
	}

	arrival := occurrence.StartAt.Add(-time.Duration(result.ArrivalAdvance.Value) * time.Minute)
	result.EventStart = displayTime(*occurrence.StartAt, input.DisplayLocation)
	result.ArrivalTarget = displayTime(arrival, input.DisplayLocation)

	if result.TravelRequired && result.TravelMinutes == nil {
		result.Status = CalculationNeedsInput
		result.Reasons = append(result.Reasons, ReasonTravelUnknown)
		if input.OverrideReviewRequired {
			result.Reasons = append(result.Reasons, ReasonOverrideReview)
		}
		return result
	}

	if !result.TravelRequired {
		preparation := arrival.Add(-time.Duration(result.MarginMinutes.Value) * time.Minute)
		preparation = preparation.Add(-time.Duration(result.PreparationMinutes.Value) * time.Minute)
		result.PreparationStart = displayTime(preparation, input.DisplayLocation)
	} else {
		departure := arrival.Add(-time.Duration(result.TravelMinutes.Value) * time.Minute)
		departure = departure.Add(-time.Duration(result.MarginMinutes.Value) * time.Minute)
		preparation := departure.Add(-time.Duration(result.PreparationMinutes.Value) * time.Minute)
		result.Departure = displayTime(departure, input.DisplayLocation)
		result.PreparationStart = displayTime(preparation, input.DisplayLocation)
	}

	if input.OverrideReviewRequired {
		result.Status = CalculationNeedsInput
		result.Reasons = append(result.Reasons, ReasonOverrideReview)
	}
	return result
}

func displayTime(value time.Time, location *time.Location) *time.Time {
	displayed := value.In(location)
	return &displayed
}

func copyPointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}
