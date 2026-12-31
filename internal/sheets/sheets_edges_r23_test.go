package sheets

import (
	"strings"
	"testing"
)

func TestSheetsEdgesR23ValidationAndBounds(t *testing.T) {
	t.Run("bearer_token_validation_edges", func(t *testing.T) {
		tokenStr := strings.Repeat("a", 32)
		if !isValidBearerToken(tokenStr) {
			t.Errorf("expected valid bearer token for %q", tokenStr)
		}

		invalidToken := string([]byte{'a', 'b', 0})
		if isValidBearerToken(invalidToken) {
			t.Errorf("expected invalid bearer token for %q", invalidToken)
		}
	})

	t.Run("matrix_bounds_edges", func(t *testing.T) {
		matrix := [][]int{
			{1, 2},
			{3, 4},
		}
		err := checkMatrixBounds(matrix, 10, 10)
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}

		errOversize := checkMatrixBounds(matrix, 1, 1)
		if errOversize == nil {
			t.Error("expected error for oversize matrix")
		}
	})

	t.Run("flexible_float_repeat_edges", func(t *testing.T) {
		numStr := strings.Repeat("9", 3) + "." + strings.Repeat("5", 2)
		val, err := ParseFlexibleFloat(numStr)
		if err != nil {
			t.Errorf("unexpected error parsing %s: %v", numStr, err)
		}
		if val <= 0 {
			t.Errorf("expected positive float, got %f", val)
		}
	})
}
