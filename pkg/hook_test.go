package pkg_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/deckhouse/module-sdk/pkg"
)

func TestEnabledConditionValidation(t *testing.T) {
	t.Run("empty expression is valid", func(t *testing.T) {
		assert.NoError(t, (&pkg.HookConfig{}).Validate())
		assert.NoError(t, (&pkg.ApplicationHookConfig{EnabledCondition: "  "}).Validate())
	})

	t.Run("valid jq expression passes", func(t *testing.T) {
		assert.NoError(t, (&pkg.HookConfig{
			EnabledCondition: `.global.enabled == true and .feature == "on"`,
		}).Validate())
		assert.NoError(t, (&pkg.ApplicationHookConfig{
			EnabledCondition: `.replicas > 0`,
		}).Validate())
	})

	t.Run("invalid jq expression fails", func(t *testing.T) {
		assert.Error(t, (&pkg.HookConfig{
			EnabledCondition: `.feature ==`,
		}).Validate())
		assert.Error(t, (&pkg.ApplicationHookConfig{
			EnabledCondition: `.feature ==`,
		}).Validate())
	})
}
