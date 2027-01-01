package app

import modelprovider "github.com/casapps/casai/src/common/provider"

type ProviderConfig = modelprovider.ProviderConfig
type ProviderAgent = modelprovider.ProviderAgent

func NewProviderAgent(config ProviderConfig) (*ProviderAgent, error) {
	return modelprovider.NewProviderAgent(config)
}
