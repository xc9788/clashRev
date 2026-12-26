package service

import (
	"context"

	"clashrev/internal/builder"
	"clashrev/internal/model"
)

// SimulateProfile explains how a domain/IP would be routed by the generated
// profile. It reuses the same snapshot, health and builder pipeline as the
// preview, but does not mark the profile as served.
func (s *Service) SimulateProfile(ctx context.Context, id string, query model.RuleQuery) (*model.RuleSimulation, error) {
	profile, err := s.FindProfile(id)
	if err != nil {
		return nil, err
	}
	s.triggerOnDemand(ctx, profile)
	collection, err := s.collectProfile(profile)
	if err != nil {
		return nil, err
	}
	if profile.OnlyAlive {
		s.ensureHealth(ctx, collection.Nodes)
		s.applyHealth(collection.Nodes)
	}
	result, err := builder.Build(profile, collection.Nodes, collection.SourceGroups)
	if err != nil {
		return nil, invalid("%s", err.Error())
	}
	simulation, err := builder.Simulate(profile, result.Nodes, query)
	if err != nil {
		return nil, invalid("%s", err.Error())
	}
	return simulation, nil
}
