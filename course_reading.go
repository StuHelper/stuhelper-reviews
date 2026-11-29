package reviews

import "context"

// CourseReadingPolicy is provided by the host when it publishes a course review FAQ.
// It reports whether a signed-in account still needs to confirm the current policy.
type CourseReadingPolicy func(context.Context, Principal) (required bool, err error)

func (s *Service) checkCourseReading(ctx context.Context, p Principal, kind string) error {
	if kind != "course" || s.CourseReading == nil {
		return nil
	}
	callCtx, cancel := s.externalCtx(ctx)
	defer cancel()
	required, err := s.CourseReading(callCtx, p)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	if required {
		return conflictStateErr("review_faq_confirmation_required", "")
	}
	return nil
}

func checkPublicationDraft(t Transaction, p Principal, id string, revision int64, in Input) error {
	draft, err := t.Draft(id)
	if err != nil {
		return err
	}
	if draft.Owner != p.Subject {
		return ErrNotFound
	}
	if draft.Revision != revision {
		return revisionConflictErr(draft.Revision)
	}
	if draft.Input.Kind != in.Kind {
		return inputFieldErr("attribution_immutable", "kind")
	}
	if draft.Input.TargetID != in.TargetID {
		return inputFieldErr("attribution_immutable", "target_id")
	}
	return nil
}
