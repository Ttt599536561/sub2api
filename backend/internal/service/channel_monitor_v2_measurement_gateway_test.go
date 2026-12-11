//go:build unit || integration

package service

import "context"

// Select the fixture account while exercising the real gateway's wire codec.
type measurementTestGateway struct {
	*OpenAIGatewayService
	account *Account
}

func (g measurementTestGateway) selectMonitorProbeAccount(context.Context, *int64, string, string, map[int64]struct{}) (*Account, error) {
	return g.account, nil
}
