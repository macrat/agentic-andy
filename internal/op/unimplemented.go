package op

import (
	"context"
	"fmt"
)

// Unimplemented は、まだ実装していない操作の Run。
func Unimplemented(ctx context.Context, c *Call) (any, error) {
	return nil, fmt.Errorf("この操作はまだ実装していません")
}
