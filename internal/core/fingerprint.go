package core

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const xidExpr = "txid_snapshot_xmax(txid_current_snapshot())::text"

// markExpr is one text value that changes whenever a row of the schema catalogs is added, changed or removed.
var markExpr = buildMarkExpr()

func buildMarkExpr() string {
	tables := []string{
		"pg_class", "pg_attribute", "pg_attrdef", "pg_type", "pg_proc", "pg_namespace", "pg_constraint", "pg_index",
		"pg_trigger", "pg_rewrite", "pg_description", "pg_depend", "pg_inherits", "pg_sequence", "pg_enum", "pg_range",
		"pg_policy", "pg_extension", "pg_language", "pg_collation", "pg_operator", "pg_opclass", "pg_opfamily",
		"pg_amop", "pg_amproc", "pg_am", "pg_cast", "pg_aggregate", "pg_event_trigger", "pg_foreign_data_wrapper",
		"pg_foreign_server", "pg_foreign_table", "pg_tablespace", "pg_database", "pg_auth_members", "pg_shdescription",
		"pg_partitioned_table", "pg_default_acl", "pg_conversion", "pg_ts_config", "pg_ts_dict", "pg_ts_parser",
		"pg_ts_template", "pg_transform", "pg_statistic_ext", "pg_publication", "pg_publication_rel", "pg_init_privs",
	}
	views := []string{"pg_roles", "pg_user_mappings"}
	parts := make([]string, 0, len(tables)+len(views))

	for _, name := range tables {
		parts = append(parts, fmt.Sprintf(
			"select count(*) n, coalesce(sum(hashtext('%[1]s' || ctid::text || xmin::text)::bigint), 0) a,"+
				" coalesce(sum(hashtext(xmin::text || ctid::text || '%[1]s')::bigint), 0) b from pg_catalog.%[1]s",
			name,
		))
	}

	for _, name := range views {
		parts = append(parts, fmt.Sprintf(
			"select count(*), coalesce(sum(hashtext('%[1]s' || r::text)::bigint), 0),"+
				" coalesce(sum(hashtext(r::text || '%[1]s')::bigint), 0) from pg_catalog.%[1]s r",
			name,
		))
	}

	return "(select concat(sum(n), ':', sum(a), ':', sum(b)) from (" + strings.Join(parts, " union all ") + ") f)"
}

// schema returns what is known about the database, checked at notBefore or later when that is possible.
func (s *Session) schema(ctx context.Context, notBefore time.Time) (known snapshot, isChecked bool, err error) {
	known = s.bridge.catalog.view(s.scope)
	if known.IsUnsupported {
		return known, false, nil
	}

	if known.Mark != "" && !known.CheckedAt.Before(notBefore) {
		return known, true, nil
	}

	answer, err := s.buffered(ctx, "select "+markExpr+", "+xidExpr, port.PriorityBackground)
	if _, isRefused := errors.AsType[*port.PgError](err); isRefused {
		s.bridge.catalog.disable(s.scope)

		return known, false, nil
	}

	if err != nil {
		return known, false, err
	}

	if len(answer.Rows) != 1 || len(answer.Rows[0]) != 2 {
		return known, false, nil
	}

	s.observe(answer.Rows[0][0], answer.Rows[0][1])

	return s.bridge.catalog.view(s.scope), true, nil
}

// observe records a schema mark read together with the transaction id it was read at.
func (s *Session) observe(mark, xid port.Cell) {
	at, err := strconv.ParseInt(xid.Text, 10, 64)
	if err != nil || mark.IsNull {
		return
	}

	s.bridge.catalog.observe(s.scope, mark.Text, at)
}
