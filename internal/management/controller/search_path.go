/*
Copyright © contributors to CloudNativePG, established as
CloudNativePG a Series of LF Projects, LLC.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

SPDX-License-Identifier: Apache-2.0
*/

package controller

import (
	"context"
	"database/sql"
)

// userObjectSearchPathSQL is the search_path used for declarative DDL that
// refers to user objects by unqualified name. "$user" is left out on purpose:
// for the superuser it names a schema called "postgres", which anyone with
// CREATE on the database can create.
const userObjectSearchPathSQL = "SET LOCAL search_path TO public"

// withUserSearchPath runs fn in a transaction whose search_path is scoped to
// public, for declarative statements whose unqualified, user-supplied names
// (extension target schema, FDW handler and validator functions, publication
// tables) must resolve, and be read back, the way they did before the
// connection pool pinned search_path to pg_catalog, pg_temp. Without this a
// relocatable extension created without SCHEMA silently lands in pg_catalog.
//
// SET LOCAL is scoped to the transaction and is reverted on both COMMIT and
// ROLLBACK, so the pooled connection always goes back with the pinned
// search_path. That matters: operator-internal queries must never run with a
// schema the tenant can create objects in (CWE-426).
func withUserSearchPath(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		// This is a no-op when the transaction is committed
		_ = tx.Rollback()
	}()

	if _, err := tx.ExecContext(ctx, userObjectSearchPathSQL); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}

	return tx.Commit()
}

// execWithUserSearchPath runs a single statement through withUserSearchPath.
func execWithUserSearchPath(ctx context.Context, db *sql.DB, query string) error {
	return withUserSearchPath(ctx, db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, query)
		return err
	})
}
