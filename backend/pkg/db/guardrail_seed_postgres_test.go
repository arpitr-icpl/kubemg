package db

import (
	"testing"

	"gorm.io/gorm"
)

func volumeGuardrails(t *testing.T, gdb *gorm.DB) []GuardrailPolicy {
	t.Helper()
	template, ok := GuardrailTemplateByKey(guardrailDeleteVolume)
	if !ok {
		t.Fatalf("no preset %q", guardrailDeleteVolume)
	}
	var found []GuardrailPolicy
	if err := gdb.Where("pattern = ?", template.Pattern).Find(&found).Error; err != nil {
		t.Fatal(err)
	}
	return found
}

// asSeededBefore puts a database in the state of an install whose presets were
// seeded before the volume rule existed.
func asSeededBefore(t *testing.T, gdb *gorm.DB) {
	t.Helper()
	for _, rule := range volumeGuardrails(t, gdb) {
		if err := gdb.Delete(&rule).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := gdb.Where("key = ?", guardrailAddedMarker(guardrailDeleteVolume)).
		Delete(&Setting{}).Error; err != nil {
		t.Fatal(err)
	}
}

func migrateAgain(t *testing.T, gdb *gorm.DB) {
	t.Helper()
	if err := Migrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
}

func TestAFreshInstallHasEveryPresetOnceAndDisabled(t *testing.T) {
	_, gdb := postgresStore(t)
	migrateAgain(t, gdb)

	var all []GuardrailPolicy
	if err := gdb.Find(&all).Error; err != nil {
		t.Fatal(err)
	}
	if len(all) != len(GuardrailTemplates) {
		t.Fatalf("%d rules for %d presets", len(all), len(GuardrailTemplates))
	}
	for _, rule := range all {
		if rule.Enabled {
			t.Fatalf("%q arrived armed", rule.Name)
		}
	}
}

func TestAnOlderInstallIsGivenTheVolumePresetOnce(t *testing.T) {
	_, gdb := postgresStore(t)
	asSeededBefore(t, gdb)
	var before int64
	gdb.Model(&GuardrailPolicy{}).Count(&before)

	migrateAgain(t, gdb)
	rules := volumeGuardrails(t, gdb)
	if len(rules) != 1 || rules[0].Enabled || !rules[0].Global() {
		t.Fatalf("want one disabled fleet-wide rule, got %+v", rules)
	}
	var after int64
	gdb.Model(&GuardrailPolicy{}).Count(&after)
	if after != before+1 {
		t.Fatalf("the upgrade took %d rules to %d; only the new one belongs", before, after)
	}

	// Deleted on purpose, it stays deleted.
	if err := gdb.Delete(&rules[0]).Error; err != nil {
		t.Fatal(err)
	}
	migrateAgain(t, gdb)
	if rules := volumeGuardrails(t, gdb); len(rules) != 0 {
		t.Fatalf("a deleted rule came back: %+v", rules)
	}
}

// Somebody who already applied the same rule by hand keeps theirs, armed as they
// left it, and is not given a second.
func TestAnOlderInstallKeepsItsOwnVolumeRule(t *testing.T) {
	_, gdb := postgresStore(t)
	asSeededBefore(t, gdb)
	template, _ := GuardrailTemplateByKey(guardrailDeleteVolume)
	if err := gdb.Create(&GuardrailPolicy{Name: "Ours", Pattern: template.Pattern,
		Target: template.Target, Action: template.Action, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}

	migrateAgain(t, gdb)
	rules := volumeGuardrails(t, gdb)
	if len(rules) != 1 || rules[0].Name != "Ours" || !rules[0].Enabled {
		t.Fatalf("want only the rule they wrote, got %+v", rules)
	}
}
