package postgres

import (
	"context"

	reviews "github.com/StuHelper/stuhelper-reviews"
	"github.com/StuHelper/stuhelper-reviews/internal/activityday"
)

// CheckRuntime rejects migration identities and privileges crossing module schemas.
func (r *Repository) CheckRuntime(ctx context.Context) error {
	var unsafe bool
	err := r.DB.QueryRowContext(ctx, `SELECT rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls
 OR has_schema_privilege(current_user,'reviews','CREATE')
 OR has_database_privilege(current_user,current_database(),'CREATE')
 OR pg_has_role(current_user,'pg_read_all_data','MEMBER')
 OR pg_has_role(current_user,'pg_write_all_data','MEMBER')
 OR EXISTS(SELECT 1 FROM pg_namespace WHERE nspname='reviews' AND nspowner=(SELECT oid FROM pg_roles WHERE rolname=current_user))
 OR EXISTS (
  SELECT 1 FROM (VALUES ('reviews.audit'), ('reviews.discovery_history'), ('reviews.activity_history'), ('reviews.entry_public_ids')) AS protected(relation)
  WHERE has_table_privilege(current_user, relation, 'DELETE,TRUNCATE')
     OR has_any_column_privilege(current_user, relation, 'UPDATE')
 )
 OR NOT has_table_privilege(current_user,'reviews.entry_public_ids','SELECT')
 OR EXISTS (
  SELECT 1 FROM (VALUES ('SELECT'), ('INSERT'), ('UPDATE'), ('DELETE')) AS required(privilege)
  WHERE NOT has_table_privilege(current_user,'reviews.teacher_notes',privilege)
 )
 OR has_any_column_privilege(current_user,'reviews.entry_public_ids','INSERT')
 OR EXISTS(SELECT 1 FROM pg_namespace WHERE nspname NOT IN ('reviews','public','information_schema') AND nspname NOT LIKE 'pg_%' AND has_schema_privilege(current_user,oid,'USAGE'))
 OR NOT EXISTS (SELECT 1 FROM reviews.activity_retention WHERE singleton AND time_zone=$1)
 FROM pg_roles WHERE rolname=current_user`, activityday.Zone).Scan(&unsafe)
	if err != nil || unsafe {
		return reviews.ErrUnavailable
	}
	return nil
}

// CheckReadingRuntime verifies the host can admit reads and perform bounded
// retention without giving the runtime identity direct deletion of case audit.
func (r *Repository) CheckReadingRuntime(ctx context.Context) error {
	var ready bool
	err := r.DB.QueryRowContext(ctx, `SELECT
 has_function_privilege('reviews.take_reading_quota(text,integer)','EXECUTE')
 AND has_function_privilege('reviews.prune_reading_access(integer)','EXECUTE')
 AND has_table_privilege('reviews.reading_cases','SELECT')
 AND has_table_privilege('reviews.reading_appeals','SELECT')
 AND has_table_privilege('reviews.reading_case_audit','INSERT')
 AND NOT has_table_privilege('reviews.reading_cases','DELETE,TRUNCATE')
 AND NOT has_table_privilege('reviews.reading_case_audit','DELETE,TRUNCATE')
 AND NOT has_any_column_privilege('reviews.reading_case_audit','UPDATE')`).Scan(&ready)
	if err != nil || !ready {
		return reviews.ErrUnavailable
	}
	return nil
}
