package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/rakunlabs/query"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/pricing"
)

// GetAgentBudgetAPI handles GET /api/v1/agents/{id}/budget.
func (s *Server) GetAgentBudgetAPI(w http.ResponseWriter, r *http.Request) {
	if s.agentBudgetStore == nil || s.costEventStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	agentID := r.PathValue("id")
	if agentID == "" {
		httpResponse(w, "agent id is required", http.StatusBadRequest)
		return
	}

	record, err := s.agentBudgetStore.GetAgentBudget(r.Context(), agentID)
	if err != nil {
		slog.Error("get agent budget failed", "agent_id", agentID, "error", err)
		httpResponse(w, fmt.Sprintf("failed to get agent budget: %v", err), http.StatusInternalServerError)
		return
	}

	if record == nil {
		// No configured budget is a normal state of an existing agent. Resolve
		// its identity before returning that state, so foreign/missing agents
		// still follow the same not-found contract as GetAgent.
		if s.agentStore == nil {
			httpResponse(w, "store not configured", http.StatusServiceUnavailable)
			return
		}
		agent, err := s.agentStore.GetAgent(r.Context(), agentID)
		if err != nil {
			httpResponse(w, fmt.Sprintf("failed to get agent: %v", err), http.StatusInternalServerError)
			return
		}
		if agent == nil {
			httpResponse(w, fmt.Sprintf("agent %q not found", agentID), http.StatusNotFound)
			return
		}
		httpResponseJSON(w, nil, http.StatusOK)
		return
	}
	record, err = s.deriveAgentBudget(r.Context(), record, time.Now())
	if err != nil {
		slog.Error("derive agent budget failed", "agent_id", agentID, "error", err)
		httpResponse(w, fmt.Sprintf("failed to get agent budget: %v", err), http.StatusInternalServerError)
		return
	}

	httpResponseJSON(w, record, http.StatusOK)
}

// SetAgentBudgetAPI handles PUT /api/v1/agents/{id}/budget.
func (s *Server) SetAgentBudgetAPI(w http.ResponseWriter, r *http.Request) {
	if s.agentBudgetStore == nil || s.costEventStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	agentID := r.PathValue("id")
	if agentID == "" {
		httpResponse(w, "agent id is required", http.StatusBadRequest)
		return
	}

	var req service.AgentBudget
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	req.AgentID = agentID
	if !validAgentBudgetLimit(req.MonthlyLimit) {
		httpResponse(w, "monthly_limit must be a finite non-negative number", http.StatusBadRequest)
		return
	}
	schedule, err := service.NormalizeBudgetSchedule(req.BudgetSchedule)
	if err != nil {
		httpResponse(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.BudgetSchedule = schedule
	now := time.Now()
	start, end, err := service.BudgetPeriodBounds(now, schedule)
	if err != nil {
		httpResponse(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.PeriodStart = start.Format(time.RFC3339)
	req.PeriodEnd = end.Format(time.RFC3339)
	summary, usageErr := s.costEventStore.GetUsageSummary(r.Context(), service.UsageFilter{
		From: start.Format(time.RFC3339), To: end.Format(time.RFC3339), AgentIDs: []string{agentID},
	})
	if usageErr != nil {
		httpResponse(w, fmt.Sprintf("failed to get agent budget spend: %v", usageErr), http.StatusInternalServerError)
		return
	}
	req.CurrentSpend = summary.CostCents / 100

	if err := s.agentBudgetStore.SetAgentBudget(r.Context(), req); err != nil {
		slog.Error("set agent budget failed", "agent_id", agentID, "error", err)
		httpResponse(w, fmt.Sprintf("failed to set agent budget: %v", err), http.StatusInternalServerError)
		return
	}

	record, err := s.agentBudgetStore.GetAgentBudget(r.Context(), agentID)
	if err != nil {
		httpResponse(w, fmt.Sprintf("failed to get updated agent budget: %v", err), http.StatusInternalServerError)
		return
	}
	if record == nil {
		record = &req
	}
	record, err = s.deriveAgentBudget(r.Context(), record, now)
	if err != nil {
		httpResponse(w, fmt.Sprintf("failed to get updated agent budget: %v", err), http.StatusInternalServerError)
		return
	}
	httpResponseJSON(w, record, http.StatusOK)
}

// GetAgentUsageAPI handles GET /api/v1/agents/{id}/usage.
func (s *Server) GetAgentUsageAPI(w http.ResponseWriter, r *http.Request) {
	if s.agentBudgetStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	agentID := r.PathValue("id")
	if agentID == "" {
		httpResponse(w, "agent id is required", http.StatusBadRequest)
		return
	}

	q, err := query.Parse(r.URL.RawQuery)
	if err != nil {
		httpResponse(w, fmt.Sprintf("invalid query: %v", err), http.StatusBadRequest)
		return
	}

	records, err := s.agentBudgetStore.GetAgentUsage(r.Context(), agentID, q)
	if err != nil {
		slog.Error("get agent usage failed", "agent_id", agentID, "error", err)
		httpResponse(w, fmt.Sprintf("failed to get agent usage: %v", err), http.StatusInternalServerError)
		return
	}

	if records == nil {
		records = &service.ListResult[service.AgentUsageRecord]{Data: []service.AgentUsageRecord{}}
	}

	httpResponseJSON(w, records, http.StatusOK)
}

// GetAgentSpendAPI handles GET /api/v1/agents/{id}/spend.
func (s *Server) GetAgentSpendAPI(w http.ResponseWriter, r *http.Request) {
	if s.agentBudgetStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	agentID := r.PathValue("id")
	if agentID == "" {
		httpResponse(w, "agent id is required", http.StatusBadRequest)
		return
	}

	totalSpend, err := s.agentBudgetStore.GetAgentTotalSpend(r.Context(), agentID)
	if err != nil {
		slog.Error("get agent spend failed", "agent_id", agentID, "error", err)
		httpResponse(w, fmt.Sprintf("failed to get agent spend: %v", err), http.StatusInternalServerError)
		return
	}

	httpResponseJSON(w, map[string]any{"agent_id": agentID, "total_spend": totalSpend}, http.StatusOK)
}

// ListModelPricingAPI handles GET /api/v1/model-pricing.
func (s *Server) ListModelPricingAPI(w http.ResponseWriter, r *http.Request) {
	if s.agentBudgetStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	records, err := s.agentBudgetStore.ListModelPricing(r.Context())
	if err != nil {
		slog.Error("list model pricing failed", "error", err)
		httpResponse(w, fmt.Sprintf("failed to list model pricing: %v", err), http.StatusInternalServerError)
		return
	}

	if records == nil {
		records = []service.ModelPricing{}
	}

	httpResponseJSON(w, records, http.StatusOK)
}

// SetModelPricingAPI handles POST /api/v1/model-pricing.
func (s *Server) SetModelPricingAPI(w http.ResponseWriter, r *http.Request) {
	if s.agentBudgetStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	var req service.ModelPricing
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}
	if req.ProviderKey == "" {
		httpResponse(w, "provider_key is required", http.StatusBadRequest)
		return
	}
	if req.Model == "" {
		httpResponse(w, "model is required", http.StatusBadRequest)
		return
	}
	if err := pricing.ValidateRules(req.Rules); err != nil {
		httpResponse(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.ManualOverride = true

	if err := s.agentBudgetStore.SetModelPricing(r.Context(), req); err != nil {
		slog.Error("set model pricing failed", "error", err)
		httpResponse(w, fmt.Sprintf("failed to set model pricing: %v", err), http.StatusInternalServerError)
		return
	}

	httpResponse(w, "pricing updated", http.StatusOK)
}

// DeleteModelPricingAPI handles DELETE /api/v1/model-pricing/{id}.
func (s *Server) DeleteModelPricingAPI(w http.ResponseWriter, r *http.Request) {
	if s.agentBudgetStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}
	id := r.PathValue("id")
	if id == "" {
		httpResponse(w, "pricing id is required", http.StatusBadRequest)
		return
	}
	if err := s.agentBudgetStore.DeleteModelPricing(r.Context(), id); err != nil {
		slog.Error("delete model pricing failed", "id", id, "error", err)
		httpResponse(w, fmt.Sprintf("failed to delete model pricing: %v", err), http.StatusInternalServerError)
		return
	}
	httpResponse(w, "pricing deleted", http.StatusOK)
}

// ResetModelPricingAPI handles POST /api/v1/model-pricing/{id}/reset.
func (s *Server) ResetModelPricingAPI(w http.ResponseWriter, r *http.Request) {
	if s.agentBudgetStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}
	id := r.PathValue("id")
	if id == "" {
		httpResponse(w, "pricing id is required", http.StatusBadRequest)
		return
	}
	if err := s.agentBudgetStore.ResetModelPricingOverride(r.Context(), id); err != nil {
		slog.Error("reset model pricing failed", "id", id, "error", err)
		httpResponse(w, fmt.Sprintf("failed to reset model pricing: %v", err), http.StatusInternalServerError)
		return
	}
	httpResponse(w, "pricing reset", http.StatusOK)
}
