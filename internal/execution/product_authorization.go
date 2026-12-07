package execution

import (
	"context"
	"encoding/json"
	"time"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// AuthorizationView is the closed, customer-safe authorization projection.
type AuthorizationView struct {
	ExecutionID      string `json:"executionId"`
	State            string `json:"state"`
	RuntimeSessionID string `json:"runtimeSessionId"`
	LeaseFamilyID    string `json:"leaseFamilyId"`
	Sequence         int64  `json:"sequence"`
	RefreshAfter     string `json:"refreshAfter"`
	ExpiresAt        string `json:"expiresAt"`
}

func (p ProductProvenance) Authorization(id string) AuthorizationView {
	return AuthorizationView{id, p.AuthorizationState, p.RuntimeSessionID, p.LeaseFamilyID, p.Sequence,
		p.RefreshAfter.UTC().Format(constants.ExecutionTimestampLayout), p.ExpiresAt.UTC().Format(constants.ExecutionTimestampLayout)}
}

func ValidAuthorizationProjection(p ProductProvenance) bool {
	return ValidProductProvenance(&p) && validPublicPhase(p.AuthorizationState, p.RenewalReason)
}

func validPublicPhase(state, reason string) bool {
	if state == string(constants.ProductAuthorizationRenewalRequired) {
		return reason == string(constants.ProductRenewalScheduled) || reason == string(constants.ProductRenewalAttemptBudget)
	}
	return reason == "" && oneOf(state, string(constants.ProductAuthorizationActive), string(constants.ProductAuthorizationExpired), string(constants.ProductAuthorizationEnded))
}

type ProductAuthorizationTx interface {
	ReadProductAuthorization(context.Context, string) (*ProductAuthorizationState, error) // nil for Development
	UpdateProductAuthorization(context.Context, string, ProductProvenance, string, string) error
}

type ProductPublication struct {
	RunGroupID    string
	Expected      ProductProvenance
	State, Reason string
	Now           time.Time
}

type ProductPublicationAck struct {
	Disposition constants.ProductPublicationDisposition
	Provenance  ProductProvenance
}

func ProductAuthorizationEvent(id string, p ProductProvenance, now time.Time) (PendingEvent, error) {
	if !ValidID(id) || !ValidAuthorizationProjection(p) || now.IsZero() {
		return PendingEvent{}, xerror.ErrExecutionInvalidInput
	}
	event := PendingEvent{RunGroupID: id, OccurredAt: now, Type: constants.EventAuthorizationStateChanged}
	var payload any = p.Authorization(id)
	if p.AuthorizationState == string(constants.ProductAuthorizationRenewalRequired) {
		event.Type = constants.EventAuthorizationRenewalRequired
		payload = struct {
			Authorization AuthorizationView `json:"authorization"`
			Reason        string            `json:"reason"`
		}{p.Authorization(id), p.RenewalReason}
	}
	raw, err := json.Marshal(payload)
	event.Payload = raw
	if err != nil || !ValidEvent(event) {
		return PendingEvent{}, xerror.ErrExecutionInvalidInput
	}
	return event, nil
}

func validAuthorizationPayload(fields map[string]json.RawMessage, id string, required bool) bool {
	reason := ""
	if required {
		if len(fields) != 2 {
			return false
		}
		reason = stringField(fields["reason"])
		inner, ok := eventFields(fields["authorization"])
		if !ok {
			return false
		}
		fields = inner
	}
	if len(fields) != 7 || stringField(fields["executionId"]) != id || !ValidID(stringField(fields["runtimeSessionId"])) || !ValidID(stringField(fields["leaseFamilyId"])) {
		return false
	}
	state := stringField(fields["state"])
	if required != (state == string(constants.ProductAuthorizationRenewalRequired)) || !validPublicPhase(state, reason) {
		return false
	}
	sequence := integerField(fields["sequence"])
	refresh, err := time.Parse(constants.ExecutionTimestampLayout, stringField(fields["refreshAfter"]))
	expires, endErr := time.Parse(constants.ExecutionTimestampLayout, stringField(fields["expiresAt"]))
	return sequence >= constants.ExecutionLeaseInitialSequence && sequence <= constants.ExecutionLeaseMaxSequence && err == nil && endErr == nil && expires.After(refresh) &&
		refresh.UTC().Format(constants.ExecutionTimestampLayout) == stringField(fields["refreshAfter"]) && expires.UTC().Format(constants.ExecutionTimestampLayout) == stringField(fields["expiresAt"])
}

// ProductSafeError maps internal outcomes to fixed text without copying private details.
func ProductSafeError(code string) *xerror.CommandError {
	message := constants.ProductFailureMessage
	switch code {
	case constants.DeviceNotFound:
		message = "device is no longer connected"
	case constants.DeviceUnauthorized:
		message = "device authorization is required"
	case constants.DeviceOffline:
		message = "device is offline"
	case constants.DeviceNotReady:
		message = "device is not ready"
	case constants.DeviceDisconnected:
		message = "device disconnected"
	case constants.ExecutionInterruptedCode:
		message = constants.ExecutionInterruptedMessage
	default:
		code = constants.CommandFailed
	}
	return &xerror.CommandError{Code: code, Message: message, Retryable: false}
}

// ProjectProductEvent validates and rebuilds a safe envelope; false means a known hidden type.
func ProjectProductEvent(event Event) (Event, bool, error) {
	now, err := time.Parse(constants.ExecutionTimestampLayout, event.OccurredAt)
	if err != nil || !ValidEvent(PendingEvent{Type: event.Type, OccurredAt: now, RunGroupID: event.RunGroupID, DeviceExecutionID: event.DeviceExecutionID, NodeAttemptID: event.NodeAttemptID, NodeID: event.NodeID, Payload: event.Payload}) {
		return Event{}, false, xerror.ErrRecoveryIntegrity
	}
	result := Event{Product: true, Cursor: event.Cursor, Type: event.Type, OccurredAt: event.OccurredAt, RunGroupID: event.RunGroupID}
	var payload any
	switch event.Type {
	case constants.EventAttemptStateChanged, constants.EventRetryScheduled:
		return Event{}, false, nil
	case constants.EventDeviceStateChanged:
		var stored struct {
			Status string               `json:"status"`
			Error  *xerror.CommandError `json:"error"`
		}
		if json.Unmarshal(event.Payload, &stored) != nil {
			return Event{}, false, xerror.ErrRecoveryIntegrity
		}
		var safe *xerror.CommandError
		if stored.Error != nil {
			safe = ProductSafeError(stored.Error.Code)
		}
		payload = struct {
			Status string               `json:"status"`
			Error  *xerror.CommandError `json:"error,omitempty"`
		}{stored.Status, safe}
		result.DeviceExecutionID = event.DeviceExecutionID
	case constants.EventPublisherMessage:
		var message PublisherMessage
		if json.Unmarshal(event.Payload, &message) != nil || !message.Valid() {
			return Event{}, false, xerror.ErrRecoveryIntegrity
		}
		payload = message
		result.DeviceExecutionID = event.DeviceExecutionID
	case constants.EventRunGroupStateChanged:
		var state struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(event.Payload, &state) != nil {
			return Event{}, false, xerror.ErrRecoveryIntegrity
		}
		payload = state
	case constants.EventAuthorizationStateChanged:
		var view AuthorizationView
		if json.Unmarshal(event.Payload, &view) != nil {
			return Event{}, false, xerror.ErrRecoveryIntegrity
		}
		payload = view
	case constants.EventAuthorizationRenewalRequired:
		var required struct {
			Authorization AuthorizationView `json:"authorization"`
			Reason        string            `json:"reason"`
		}
		if json.Unmarshal(event.Payload, &required) != nil {
			return Event{}, false, xerror.ErrRecoveryIntegrity
		}
		payload = required
	default:
		return Event{}, false, xerror.ErrRecoveryIntegrity
	}
	result.Payload, err = json.Marshal(payload)
	return result, true, err
}
