package guestclient

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/albertsko/sbxr/internal/host/network/continuity"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const maxClockRTT = 250 * time.Millisecond

// ClockSample reads guest realtime and checks the echoed boot identity and fresh request nonce.
func (c *Client) ClockSample(ctx context.Context, bootID string, token [32]byte) (time.Time, error) {
	result, _, err := c.probeClock(ctx, bootID, token)
	if err != nil {
		return time.Time{}, err
	}

	return time.Unix(0, result.UnixNano), nil
}

// SyncClock corrects guest realtime when needed, then verifies the correction with an independent sample.
func (c *Client) SyncClock(ctx context.Context, bootID string, token [32]byte) error {
	sample, plan, err := c.probeClock(ctx, bootID, token)
	if err != nil || !plan.Correct {
		return err
	}

	params := guestapi.ClockAdjustRequest{
		BootID: bootID, Token: hex.EncodeToString(token[:]),
		Challenge: sample.Challenge, HostUnixNano: plan.HostMidpoint.UnixNano(),
	}

	var adjusted guestapi.ClockAdjustResponse
	if err := c.callWithTimeout(ctx, maxClockRTT, guestapi.MethodClockAdjust, params, &adjusted); err != nil {
		return err
	}

	if adjusted.Challenge != sample.Challenge {
		return errors.New("guest clock adjustment identity mismatch")
	}

	_, verified, err := c.probeClock(ctx, bootID, token)
	if err != nil {
		return err
	}

	if !verified.WithinTarget {
		return errors.New("verified guest clock error exceeds one second")
	}

	return nil
}

func (c *Client) probeClock(
	ctx context.Context,
	bootID string,
	token [32]byte,
) (guestapi.ClockSampleResponse, continuity.ClockPlan, error) {
	nonce := NewControlToken()
	params := guestapi.ClockSampleRequest{
		BootID: bootID,
		Token:  hex.EncodeToString(token[:]),
		Nonce:  hex.EncodeToString(nonce[:]),
	}

	var result guestapi.ClockSampleResponse

	sent := time.Now()

	if err := c.callWithTimeout(ctx, maxClockRTT, guestapi.MethodClockSample, params, &result); err != nil {
		return guestapi.ClockSampleResponse{}, continuity.ClockPlan{}, err
	}

	received := time.Now()

	var challenge [32]byte
	if len(result.Challenge) != hex.EncodedLen(len(challenge)) || result.BootID != bootID ||
		result.Nonce != params.Nonce {
		return guestapi.ClockSampleResponse{}, continuity.ClockPlan{}, errors.New(
			"guest clock sample identity mismatch",
		)
	}

	if _, err := hex.Decode(challenge[:], []byte(result.Challenge)); err != nil {
		return guestapi.ClockSampleResponse{}, continuity.ClockPlan{}, errors.New("invalid guest clock challenge")
	}

	plan, err := continuity.PlanClockCorrection(continuity.ClockProbe{
		HostSentAt: sent, GuestSampledAt: time.Unix(0, result.UnixNano),
		HostReceivedAt: received, MonotonicRoundTrip: received.Sub(sent),
	}, continuity.ClockPolicy{
		MaxRoundTrip: maxClockRTT, CorrectionThreshold: continuity.ClockCorrectionThreshold,
		TargetTolerance: continuity.ClockTargetTolerance,
	})
	if err != nil {
		return guestapi.ClockSampleResponse{}, continuity.ClockPlan{}, fmt.Errorf(
			"validate guest clock sample: %w",
			err,
		)
	}

	return result, plan, nil
}
