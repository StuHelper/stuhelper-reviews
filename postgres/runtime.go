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
  SELECT 1 FROM (VALUES ('reviews.audit'), ('reviews.discovery_history'), ('reviews.activity_history'), ('reviews.entry_public_ids'), ('reviews.presentation_history')) AS protected(relation)
  WHERE has_table_privilege(current_user, relation, 'DELETE,TRUNCATE')
     OR has_any_column_privilege(current_user, relation, 'UPDATE')
 )
 OR EXISTS (
  SELECT 1 FROM (VALUES ('reviews.presentations','SELECT'), ('reviews.presentations','INSERT'),
   ('reviews.presentations','UPDATE'), ('reviews.presentation_history','SELECT'), ('reviews.presentation_history','INSERT')) AS required(relation,privilege)
  CROSS JOIN (VALUES ('heat_weights'), ('heat_window_days')) AS policy(column_name)
  WHERE NOT has_column_privilege(current_user, relation, column_name, privilege)
 )
 OR NOT has_table_privilege(current_user,'reviews.entry_public_ids','SELECT')
 OR NOT has_table_privilege(current_user,'reviews.list_cursor_key','SELECT')
 OR has_table_privilege(current_user,'reviews.list_cursor_key','DELETE,TRUNCATE')
 OR has_any_column_privilege(current_user,'reviews.list_cursor_key','INSERT,UPDATE')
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
