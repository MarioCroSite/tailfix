package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"tailfix/internal/domain"
	"tailfix/internal/obs"
	"tailfix/internal/ports"
)

// Schemas are static — computed once at package init so the hot path pays no cost.
var (
	triageSchema   = mustSchema[domain.TriageResult]("TriageResult")
	analysisSchema = mustSchema[domain.Analysis]("Analysis")
	patchSchema    = mustSchema[domain.Patch]("Patch")
)

func mustSchema[T any](name string) map[string]any {
	s, err := ports.SchemaFor[T]()
	if err != nil {
		panic(fmt.Sprintf("tailfix: compute %s schema: %v", name, err))
	}
	return s
}

type Pipeline struct {
	llm       ports.LLMProvider
	target    ports.PRTarget
	status    ports.StatusReporter
	validator ports.CodeValidator // nil = skip validation
	log       *slog.Logger
}

type Option func(*Pipeline)

func WithValidator(v ports.CodeValidator) Option {
	return func(p *Pipeline) { p.validator = v }
}

func WithLogger(log *slog.Logger) Option {
	return func(p *Pipeline) { p.log = log }
}

func New(provider ports.LLMProvider, target ports.PRTarget, status ports.StatusReporter, opts ...Option) *Pipeline {
	p := &Pipeline{
		llm:    provider,
		target: target,
		status: status,
		log:    slog.Default(),
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

func (p *Pipeline) Run(ctx context.Context, inc domain.Incident) error {
	ctx = obs.WithFlowID(ctx, "flow-"+inc.ID)
	log := obs.LoggerFrom(ctx, p.log)

	p.status.Detected(inc)
	log.Info("pipeline started", "incident_id", inc.ID, "service", inc.Service)

	triage, err := p.triage(ctx, inc)
	if err != nil {
		return fmt.Errorf("triage: %w", err)
	}
	if !triage.Actionable {
		p.status.Skipped(inc.ID, triage.Summary)
		log.Info("pipeline skipped", "reason", triage.Summary)
		return nil
	}

	analysis, err := p.analyse(ctx, inc, triage)
	if err != nil {
		return fmt.Errorf("analysis: %w", err)
	}
	p.status.Planned(analysis.Plan)
	log.Info("pipeline analysis complete", "plan", analysis.Plan)

	p.status.Fixing()
	patch, err := p.remediate(ctx, inc, analysis)
	if err != nil {
		return fmt.Errorf("remediation: %w", err)
	}

	if p.validator != nil {
		for filePath, content := range patch.Files {
			ext := strings.TrimPrefix(filepath.Ext(filePath), ".")
			vr, vErr := p.validator.Validate(ctx, content, ext)
			if vErr != nil {
				return fmt.Errorf("validate %s: %w", filePath, vErr)
			}
			if !vr.OK {
				return fmt.Errorf("patch %s rejected: %s", filePath, strings.Join(vr.Diagnostics, "; "))
			}
		}
	}

	prURL, err := p.target.OpenDraftPR(ctx, patch)
	if err != nil {
		return fmt.Errorf("open PR: %w", err)
	}
	p.status.Done(prURL)
	log.Info("pipeline done", "pr_url", prURL)

	return nil
}

func (p *Pipeline) triage(ctx context.Context, inc domain.Incident) (domain.TriageResult, error) {
	req := triageRequest(inc)
	resp, err := p.llm.Complete(ctx, ports.LLMRequest{
		System:     req.System,
		User:       req.User,
		Schema:     triageSchema,
		SchemaName: "TriageResult",
	})
	if err != nil {
		return domain.TriageResult{}, err
	}
	var tr domain.TriageResult
	if err := resp.Decode(&tr); err != nil {
		return domain.TriageResult{}, fmt.Errorf("parse triage response: %w", err)
	}
	return tr, nil
}

func (p *Pipeline) analyse(ctx context.Context, inc domain.Incident, triage domain.TriageResult) (domain.Analysis, error) {
	req := analysisRequest(inc, triage)
	resp, err := p.llm.Complete(ctx, ports.LLMRequest{
		System:     req.System,
		User:       req.User,
		Schema:     analysisSchema,
		SchemaName: "Analysis",
	})
	if err != nil {
		return domain.Analysis{}, err
	}
	var an domain.Analysis
	if err := resp.Decode(&an); err != nil {
		return domain.Analysis{}, fmt.Errorf("parse analysis response: %w", err)
	}
	return an, nil
}

func (p *Pipeline) remediate(ctx context.Context, inc domain.Incident, analysis domain.Analysis) (domain.Patch, error) {
	req := remediationRequest(inc, analysis)
	resp, err := p.llm.Complete(ctx, ports.LLMRequest{
		System:     req.System,
		User:       req.User,
		Schema:     patchSchema,
		SchemaName: "Patch",
	})
	if err != nil {
		return domain.Patch{}, err
	}
	var patch domain.Patch
	if err := resp.Decode(&patch); err != nil {
		return domain.Patch{}, fmt.Errorf("parse remediation response: %w", err)
	}
	return patch, nil
}
