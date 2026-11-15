package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestVersionIsTheOneBuildStamp(t *testing.T) {
	// Release builds overwrite this variable; an unstamped build is "dev".
	assert.Equal(t, "dev", Version, "the source default is the documented fallback")

	assert.Equal(
		t,
		Version,
		(&Client{}).Version(),
		"the client and the package variable must report the same version",
	)
}
