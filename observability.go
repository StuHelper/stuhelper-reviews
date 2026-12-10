package reviews

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const diagnosticTracerName = "github.com/StuHelper/stuhelper-reviews"

func ClassifyDiagnosticCategory(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrUnauthenticated):
		return "unauthenticated"
	case errors.Is(err, ErrInput):
		return "invalid_input"
	case errors.Is(err, ErrForbidden):
		return "forbidden"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrConflict), errors.Is(err, ErrWindow):
		return "conflict"
	default:
		return "unavailable"
	}
}

func SanitizeSQLState(code string) string {
	if len(code) != 5 {
		return ""
	}
	for i := 0; i < 5; i++ {
		c := code[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z')) {
			return ""
		}
	}
	return code
}

// RecordDiagnosticSpan records a strictly desensitized OpenTelemetry span for an
// operational error. It never captures user subjects, school IDs, query values,
// SQL text, or review bodies.
func RecordDiagnosticSpan(ctx context.Context, op, dep, category, sqlState string, start time.Time) {
	if ctx == nil {
		ctx = context.Background()
	}
	dur := time.Since(start)
	if dur < 0 {
		dur = 0
	}
	attrs := []attribute.KeyValue{
		attribute.String("reviews.operation", op),
		attribute.String("reviews.dependency", dep),
		attribute.String("reviews.category", category),
		attribute.Int64("reviews.duration_ms", dur.Milliseconds()),
	}
	if code := SanitizeSQLState(sqlState); code != "" {
		attrs = append(attrs, attribute.String("db.sqlstate", code))
	}
	_, span := otel.Tracer(diagnosticTracerName).Start(
		ctx,
		dep+"."+op,
		trace.WithTimestamp(start),
		trace.WithAttributes(attrs...),
	)
	if category != "ok" {
		span.SetStatus(codes.Error, category)
	}
	span.End()
}

func (s *Service) emitDiagnostic(ctx context.Context, op, dep string, start time.Time, err error) {
	if err == nil || s == nil {
		return
	}
	RecordDiagnosticSpan(ctx, op, dep, ClassifyDiagnosticCategory(err), "", start)
}

func (s *Service) catalogTargetFor(ctx context.Context, op, kind, id string) (Target, error) {
	if s.Catalog == nil {
		err := ErrUnavailable
		s.emitDiagnostic(ctx, op, "catalog", time.Now(), err)
		return Target{}, err
	}
	start := time.Now()
	callCtx, cancel := s.externalCtx(ctx)
	defer cancel()
	out, err := s.Catalog.Target(callCtx, kind, id)
	s.emitDiagnostic(ctx, op, "catalog", start, err)
	return out, wrapExternalErr(ctx, err)
}

func (s *Service) catalogEvidenceFor(ctx context.Context, op string, p Principal, course, term string) ([]Evidence, error) {
	if s.Catalog == nil {
		err := ErrUnavailable
		s.emitDiagnostic(ctx, op, "catalog", time.Now(), err)
		return nil, err
	}
	start := time.Now()
	callCtx, cancel := s.externalCtx(ctx)
	defer cancel()
	out, err := s.Catalog.Evidence(callCtx, p, course, term)
	s.emitDiagnostic(ctx, op, "catalog", start, err)
	return out, wrapExternalErr(ctx, err)
}
