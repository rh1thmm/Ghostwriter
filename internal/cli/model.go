package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/drhythm/ghostwriter/internal/config"
	"github.com/drhythm/ghostwriter/internal/llm"
	"github.com/drhythm/ghostwriter/internal/ui"
)

func (a *App) newModelCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "model",
		Short: "Show or change the three-model pipeline",
		Long: `Ghostwriter routes work across three tiers: a cheap router that picks a tier, a
workhorse that carries drafting volume, and a premium model for hooks, cadence,
and final polish.

Prices are part of the tier configuration, not decoration: the per-call and
total caps are computed from them. After switching a model, set its prices or
the budget guard will use the old ones.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.listModels(cmd)
		},
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "list",
			Short: "Show the configured tiers, prices, and example cost",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return a.listModels(cmd)
			},
		},
		a.newModelSetCmd(),
	)
	return cmd
}

func (a *App) listModels(cmd *cobra.Command) error {
	p := a.prompt(!isTTY(cmd))
	p.Header("model pipeline")
	for _, tier := range config.Tiers() {
		m := a.Cfg.Model(tier)
		fmt.Fprintf(p.Out(), "  %-8s %s\n", tier, p.Style(ui.Bold, m.ID))
		fmt.Fprintf(p.Out(), "           %s in / %s out per 1M\n",
			llm.FormatUSD(m.InputPricePer1MUSD), llm.FormatUSD(m.OutputPricePer1MUSD))
		// A 1k-prompt / 500-output request is a realistic small draft; showing
		// it makes price differences between tiers concrete.
		fmt.Fprintf(p.Out(), "           %s per 1k in + 500 out\n\n",
			llm.FormatUSD(llm.Cost(m, 1000, 500)))
	}
	p.Info("routing: %s", routingLabel(a.Cfg))
	p.Info("router disabled with --no-router or router_enabled=false; the free heuristic then decides")
	return nil
}

func (a *App) newModelSetCmd() *cobra.Command {
	var (
		inputPrice  float64
		outputPrice float64
		reasoning   bool
	)
	cmd := &cobra.Command{
		Use:   "set <tier> <model-id>",
		Short: "Switch one tier's model and optionally its prices",
		Example: `  ghostwriter model set premium anthropic/claude-haiku-5.5 \
      --input-price 1.00 --output-price 5.00`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			tier, err := config.ParseTier(args[0])
			if err != nil {
				return err
			}
			if tier == config.TierAuto {
				return fmt.Errorf("choose a concrete tier: router, draft, or premium")
			}
			modelID := args[1]
			updates := map[string]string{config.ModelKey(tier): modelID}
			if cmd.Flags().Changed("input-price") {
				updates[config.InputPriceKey(tier)] = formatNumber(inputPrice)
			}
			if cmd.Flags().Changed("output-price") {
				updates[config.OutputPriceKey(tier)] = formatNumber(outputPrice)
			}
			if tier == config.TierDraft && cmd.Flags().Changed("reasoning") {
				updates["draft_reasoning"] = fmt.Sprintf("%t", reasoning)
			}
			for key, value := range updates {
				if err := config.SetKey(a.ConfigPath, key, value); err != nil {
					return err
				}
			}

			a.Cfg.SetModel(tier, config.Model{
				ID:                  modelID,
				InputPricePer1MUSD:  inputPrice,
				OutputPricePer1MUSD: outputPrice,
			})
			p := a.prompt(!isTTY(cmd))
			p.Success("%s tier now uses %s", tier, modelID)
			if !cmd.Flags().Changed("input-price") || !cmd.Flags().Changed("output-price") {
				p.Warn("prices for this tier were kept; pass --input-price and --output-price to update them")
			}
			p.Info("worst-case cap: %s per call", llm.FormatUSD(a.Cfg.MaxCostPerCallUSD))
			return nil
		},
	}
	cmd.Flags().Float64Var(&inputPrice, "input-price", 0, "input price per million tokens in USD")
	cmd.Flags().Float64Var(&outputPrice, "output-price", 0, "output price per million tokens in USD")
	cmd.Flags().BoolVar(&reasoning, "reasoning", false, "allow reasoning tokens for the draft tier")
	return cmd
}

func formatNumber(f float64) string {
	return fmt.Sprintf("%g", f)
}
