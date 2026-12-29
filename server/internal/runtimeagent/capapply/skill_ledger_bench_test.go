package capapply

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

func buildOptionalSkillStates(n int) []capsync.ManagedSkillState {
	states := make([]capsync.ManagedSkillState, n)
	for i := range n {
		states[i] = capsync.ManagedSkillState{
			WinningCapabilityID: fmt.Sprintf("skl_%04d", i),
			SkillName:           fmt.Sprintf("skill-%04d", i),
			EffectiveMode:       domain.ModeOptional,
			Enabled:             false,
		}
	}
	return states
}

func cloneLedgerForBench(src map[string]managedSkillLedgerEntry) map[string]managedSkillLedgerEntry {
	dst := make(map[string]managedSkillLedgerEntry, len(src))
	maps.Copy(dst, src)
	for k, e := range dst {
		if e.LastMemberExplicit != nil {
			v := *e.LastMemberExplicit
			e.LastMemberExplicit = &v
			dst[k] = e
		}
	}
	return dst
}

func BenchmarkReconcileManagedSkillLedger_FreshOptional(b *testing.B) {
	for _, n := range []int{32, 256, 1024} {
		b.Run("N="+strconv.Itoa(n), func(b *testing.B) {
			states := buildOptionalSkillStates(n)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				ledger := make(map[string]managedSkillLedgerEntry, n)
				disabled, changed := reconcileManagedSkillLedger(ledger, []string{}, states)
				if !changed || len(disabled) != n {
					b.Fatalf("unexpected result: changed=%v len=%d", changed, len(disabled))
				}
			}
		})
	}
}

func BenchmarkReconcileManagedSkillLedger_RemoveAll(b *testing.B) {
	for _, n := range []int{32, 256, 1024} {
		b.Run("N="+strconv.Itoa(n), func(b *testing.B) {
			states := buildOptionalSkillStates(n)
			baseLedger := make(map[string]managedSkillLedgerEntry, n)
			baseDisabled, _ := reconcileManagedSkillLedger(baseLedger, []string{}, states)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				ledger := cloneLedgerForBench(baseLedger)
				b.StartTimer()
				disabled, changed := reconcileManagedSkillLedger(ledger, baseDisabled, nil)
				if !changed || len(disabled) != 0 {
					b.Fatalf("unexpected result: changed=%v len=%d", changed, len(disabled))
				}
			}
		})
	}
}

func BenchmarkReconcileManagedSkillLedger_MixedBadConditions(b *testing.B) {
	for _, n := range []int{32, 256, 1024} {
		b.Run("N="+strconv.Itoa(n), func(b *testing.B) {
			initialDisabled := make([]string, 0, n*2)
			baseLedger := make(map[string]managedSkillLedgerEntry, n)
			states := make([]capsync.ManagedSkillState, 0, n)
			tTrue := true
			tFalse := false

			for i := range n {
				var name, alt string
				switch i % 6 {
				case 0:
					name = fmt.Sprintf("skill-k-%04d", i)
					alt = fmt.Sprintf("  SKILL-\u212a-%04d  ", i)
				case 1:
					name = fmt.Sprintf("skill-s-%04d", i)
					alt = fmt.Sprintf(" \u017fkill-S-%04d ", i)
				case 2:
					name = fmt.Sprintf("SKILL-UPPER-%04d", i)
					alt = fmt.Sprintf("skill-upper-%04d", i)
				case 3:
					name = fmt.Sprintf("技能-%04d", i)
					alt = fmt.Sprintf("  技能-%04d  ", i)
				case 4:
					name = fmt.Sprintf("straße-%04d", i)
					alt = fmt.Sprintf("STRAßE-%04d", i)
				default:
					name = fmt.Sprintf("sigma-σ-%04d", i)
					alt = fmt.Sprintf("SIGMA-ς-%04d", i)
				}

				if i%2 == 0 {
					initialDisabled = append(initialDisabled, alt, alt)
				}
				switch i % 4 {
				case 0:
					baseLedger[fmt.Sprintf("existing-%04d", i)] = managedSkillLedgerEntry{
						SkillName:                 name,
						WinningCapabilityID:       "skl_old",
						PlatformOwnsGlobalDisable: true,
						LastEffectiveMode:         domain.ModeOptional,
					}
					states = append(states, capsync.ManagedSkillState{
						WinningCapabilityID: "skl_new",
						SkillName:           " " + name + " ",
						EffectiveMode:       domain.ModeOptional,
						MemberSet:           true,
						Enabled:             true,
					})
				case 1:
					states = append(states, capsync.ManagedSkillState{
						WinningCapabilityID: "skl_opt",
						SkillName:           name,
						EffectiveMode:       domain.ModeOptional,
					})
				case 2:
					v := tTrue
					baseLedger[fmt.Sprintf("clear-%04d", i)] = managedSkillLedgerEntry{
						SkillName:                         name,
						WinningCapabilityID:               "skl_clr",
						RestoreMemberGlobalDisableOnClear: true,
						LastMemberExplicit:                &v,
						LastEffectiveMode:                 domain.ModeDefault,
					}
					states = append(states, capsync.ManagedSkillState{
						WinningCapabilityID: "skl_clr",
						SkillName:           name,
						EffectiveMode:       domain.ModeDefault,
					})
				case 3:
					v := tFalse
					baseLedger[fmt.Sprintf("removed-%04d", i)] = managedSkillLedgerEntry{
						SkillName:                 name,
						WinningCapabilityID:       "skl_rem",
						PlatformOwnsGlobalDisable: true,
						LastMemberExplicit:        &v,
						LastEffectiveMode:         domain.ModeOptional,
					}
				}
			}

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				ledger := cloneLedgerForBench(baseLedger)
				b.StartTimer()
				disabled, _ := reconcileManagedSkillLedger(ledger, initialDisabled, states)
				if len(disabled) == 0 && n > 0 {
					b.Fatal("unexpected empty disabled list")
				}
			}
		})
	}
}

func BenchmarkSyncManagedSkillLedger_FreshOptional(b *testing.B) {
	for _, n := range []int{32, 256, 1024} {
		b.Run("N="+strconv.Itoa(n), func(b *testing.B) {
			states := buildOptionalSkillStates(n)
			home := b.TempDir()
			ledgerPath := filepath.Join(home, filepath.FromSlash(managedSkillsLedgerRelPath))
			settingsPath := filepath.Join(home, filepath.FromSlash(t3SettingsRelPath))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				_ = os.Remove(ledgerPath)
				_ = os.Remove(settingsPath)
				b.StartTimer()
				if err := syncManagedSkillLedger(home, states); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
