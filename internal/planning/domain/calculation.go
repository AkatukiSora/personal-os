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
	ReasonOriginUnknown         CalculationReason = "origin_unknown"
)

type ResolvedMinutes struct {
	Value  Minutes
	Source ValueSource
}

// ResolvedAlias is a place alias with its source. A nil Value with
// ValueSourceOverride is the person's explicit "unknown" for an origin; a nil
// Value with ValueSourceUnknown means nothing was set anywhere.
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

// CalculateInput carries prevalidated data. Override is the saved override as it
// stands now: it is applied whenever the occurrence is eligible, whether or not
// the event changed since it was saved.
type CalculateInput struct {
	Occurrence      calendardomain.Occurrence
	Expanded        bool
	Now             time.Time
	DisplayLocation *time.Location
	Preferences     PreferenceValues
	Override        *OverrideValues
	Routes          []Route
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

	result.Origin = ResolveOrigin(input.Preferences, input.Override)
	result.Destination = ResolveDestination(occurrence, input.Override)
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

	if result.TravelRequired {
		if result.TravelMinutes == nil {
			result.Reasons = append(result.Reasons, ReasonTravelUnknown)
		}
		if result.Origin.Value == nil {
			result.Reasons = append(result.Reasons, ReasonOriginUnknown)
		}
		if len(result.Reasons) != 0 {
			result.Status = CalculationNeedsInput
			return result
		}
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
	return result
}

// ResolveOrigin applies the departure-place order: the occurrence's explicit
// "unknown", the occurrence's own alias, the person's usual place, then unknown.
// An explicit unknown never falls back to the usual place.
func ResolveOrigin(preferences PreferenceValues, override *OverrideValues) ResolvedAlias {
	switch {
	case override != nil && override.OriginUnknown:
		return ResolvedAlias{Source: ValueSourceOverride}
	case override != nil && override.OriginAlias != nil:
		return ResolvedAlias{Value: copyPointer(override.OriginAlias), Source: ValueSourceOverride}
	case preferences.OriginAlias != nil:
		return ResolvedAlias{Value: copyPointer(preferences.OriginAlias), Source: ValueSourcePreference}
	default:
		return ResolvedAlias{Source: ValueSourceUnknown}
	}
}

// ResolveDestination uses the occurrence's own destination before the event
// location, so a location change moves only an inherited destination.
func ResolveDestination(occurrence calendardomain.Occurrence, override *OverrideValues) ResolvedAlias {
	switch {
	case override != nil && override.DestinationAlias != nil:
		return ResolvedAlias{Value: copyPointer(override.DestinationAlias), Source: ValueSourceOverride}
	case occurrence.Location != nil:
		return ResolvedAlias{Value: copyPointer(occurrence.Location), Source: ValueSourceEventLocation}
	default:
		return ResolvedAlias{Source: ValueSourceUnknown}
	}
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
