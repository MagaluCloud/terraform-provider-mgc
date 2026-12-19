package dns

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	clientSDK "github.com/MagaluCloud/mgc-sdk-go/client"
	dnsSDK "github.com/MagaluCloud/mgc-sdk-go/dns"
	"github.com/stretchr/testify/assert"
)

func httpError(status int) error {
	return &clientSDK.HTTPError{StatusCode: status, Status: http.StatusText(status)}
}

func TestGetResources(t *testing.T) {
	t.Parallel()
	assert.NotEmpty(t, GetResources())
}

func TestIsNotFound(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{name: "nil", err: nil, expected: false},
		{name: "404", err: httpError(http.StatusNotFound), expected: true},
		{name: "400 is a real error here", err: httpError(http.StatusBadRequest), expected: false},
		{name: "not an http error", err: errors.New("boom"), expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, isNotFound(tt.err))
		})
	}
}

// statuses replays one poll result per call; the last one repeats.
func statuses(results ...dnsSDK.OperationStatus) func() (dnsSDK.OperationStatus, error) {
	i := 0
	return func() (dnsSDK.OperationStatus, error) {
		s := results[min(i, len(results)-1)]
		i++
		return s, nil
	}
}

func TestWaitReady(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		poll    func() (dnsSDK.OperationStatus, error)
		timeout time.Duration
		wantErr string
	}{
		{
			name:    "ready on the first poll",
			poll:    statuses(dnsSDK.OperationStatusReady),
			timeout: time.Second,
		},
		{
			name:    "pending until ready",
			poll:    statuses(dnsSDK.OperationStatusPending, dnsSDK.OperationStatusPending, dnsSDK.OperationStatusReady),
			timeout: time.Second,
		},
		{
			name:    "failed stops waiting at once",
			poll:    statuses(dnsSDK.OperationStatusPending, dnsSDK.OperationStatusFailed),
			timeout: time.Hour,
			wantErr: "FAILED",
		},
		{
			name:    "pending past the timeout",
			poll:    statuses(dnsSDK.OperationStatusPending),
			timeout: 20 * time.Millisecond,
			wantErr: "timeout",
		},
		{
			name: "api error is returned",
			poll: func() (dnsSDK.OperationStatus, error) {
				return "", httpError(http.StatusInternalServerError)
			},
			timeout: time.Second,
			wantErr: "Internal Server Error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := waitReady(context.Background(), time.Millisecond, tt.timeout, tt.poll)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestWaitGone(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		results []error
		timeout time.Duration
		wantErr bool
	}{
		{name: "gone on the first poll", results: []error{httpError(http.StatusNotFound)}, timeout: time.Second},
		{name: "still there, then gone", results: []error{nil, nil, httpError(http.StatusNotFound)}, timeout: time.Second},
		{name: "a real error is not swallowed", results: []error{httpError(http.StatusInternalServerError)}, timeout: time.Second, wantErr: true},
		{name: "never gone", results: []error{nil}, timeout: 20 * time.Millisecond, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			i := 0
			poll := func() error {
				err := tt.results[min(i, len(tt.results)-1)]
				i++
				return err
			}

			err := waitGone(context.Background(), time.Millisecond, tt.timeout, poll)
			assert.Equal(t, tt.wantErr, err != nil, "err: %v", err)
		})
	}
}

func TestWaitReadyStopsWithTheContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := waitReady(ctx, time.Hour, time.Hour, statuses(dnsSDK.OperationStatusPending))
	assert.ErrorIs(t, err, context.Canceled)
}
