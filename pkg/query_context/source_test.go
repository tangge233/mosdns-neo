package query_context

import (
	"context"
	"testing"
)

func TestQuerySourceContext(t *testing.T) {
	ctx := context.Background()
	if got := QuerySourceFromContext(ctx); got != QuerySourceForeground {
		t.Fatalf("default source = %q, want %q", got, QuerySourceForeground)
	}
	if got := QuerySourceFromContext(nil); got != QuerySourceForeground {
		t.Fatalf("nil ctx source = %q, want %q", got, QuerySourceForeground)
	}
	if got := QuerySourceFromContext(WithQuerySource(ctx, "")); got != QuerySourceForeground {
		t.Fatalf("empty source = %q, want %q", got, QuerySourceForeground)
	}
	for _, source := range []QuerySource{QuerySourceLazy, QuerySourceBootstrap} {
		if got := QuerySourceFromContext(WithQuerySource(ctx, source)); got != source {
			t.Fatalf("source = %q, want %q", got, source)
		}
	}
}
