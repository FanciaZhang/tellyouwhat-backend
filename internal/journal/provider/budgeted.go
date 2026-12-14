package provider

import (
	"context"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"math"
	"time"

	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/journal/contracts"
)

type Organizer interface {
	Organize(context.Context, contracts.OrganizeRequest, bool) (Result, error)
}

type BudgetedClient struct {
	next       Organizer
	controller *costcontrol.Controller
	appID      string
	price      costcontrol.TokenPrice
}

func NewBudgetedClient(next Organizer, controller *costcontrol.Controller, appID string, price costcontrol.TokenPrice) *BudgetedClient {
	return &BudgetedClient{next: next, controller: controller, appID: appID, price: price}
}

func (client *BudgetedClient) Organize(ctx context.Context, request contracts.OrganizeRequest, pro bool) (Result, error) {
	if client == nil || client.next == nil || client.controller == nil || !client.price.Valid() {
		return Result{}, costcontrol.ErrInvalidAttempt
	}
	price := client.price
	input := contracts.ReservationTokens(request) - contracts.OutputReservationTokens
	output := contracts.OutputReservationTokens
	if _, ok := promptconfig.FromContext(ctx); ok {
		prepared, _, err := PrepareOrganize(ctx, request, pro, Config{})
		if err != nil {
			return Result{}, err
		}
		if prepared.Parameters.Price != nil {
			price = *prepared.Parameters.Price
		}
		input = len(prepared.Body) + 1024
		output = prepared.Parameters.MaxOutputTokens
	}
	operation := "journal.organize.lite"
	if pro {
		operation = "journal.organize.pro"
	}
	return client.meter(ctx, operation, price, input, output, func() (Result, error) {
		return client.next.Organize(ctx, request, pro)
	})
}

func (client *BudgetedClient) meter(ctx context.Context, operation string, price costcontrol.TokenPrice, input, output int, run func() (Result, error)) (Result, error) {
	reserved, err := price.Cost(input, output)
	if err != nil {
		return Result{}, err
	}
	lease, err := client.controller.Reserve(ctx, client.appID, operation, "ark", reserved)
	if err != nil {
		return Result{}, err
	}
	result, providerErr := run()
	actual, costErr := price.Cost(result.InputTokens, result.OutputTokens)
	_, known := result.KnownTokenTotal()
	if costErr != nil {
		actual = 0
		known = false
	}
	settlement, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = lease.Finish(settlement, actual, known, costcontrol.Outcome{Model: result.Model, Cancelled: costcontrol.IsCancellation(ctx, providerErr), Success: providerErr == nil, UsageKnown: result.InputTokens >= 0 && result.OutputTokens >= 0 && (result.InputTokens > 0 || result.OutputTokens > 0), InputTokens: max(0, result.InputTokens), OutputTokens: max(0, result.OutputTokens)})
	return result, providerErr
}

func (result Result) KnownTokenTotal() (int, bool) {
	if result.InputTokens < 0 || result.OutputTokens < 0 || result.InputTokens > math.MaxInt-result.OutputTokens {
		return 0, false
	}
	total := result.InputTokens + result.OutputTokens
	return total, total > 0
}

var _ Organizer = (*BudgetedClient)(nil)
