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
	"database/sql"
	"errors"

	"github.com/DATA-DOG/go-sqlmock"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// expectExecWithUserSearchPath registers the sqlmock expectations of a
// statement run through execWithUserSearchPath. A nil err means success.
// expectUserSearchPathTx registers the BEGIN and SET LOCAL that open every
// withUserSearchPath transaction.
func expectUserSearchPathTx(mock sqlmock.Sqlmock) {
	mock.ExpectBegin()
	mock.ExpectExec(userObjectSearchPathSQL).WillReturnResult(sqlmock.NewResult(0, 0))
}

func expectExecWithUserSearchPath(mock sqlmock.Sqlmock, query string, err error) {
	expectUserSearchPathTx(mock)
	exec := mock.ExpectExec(query)
	if err != nil {
		exec.WillReturnError(err)
		mock.ExpectRollback()
		return
	}
	exec.WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
}

var _ = Describe("execWithUserSearchPath", func() {
	var (
		db     *sql.DB
		dbMock sqlmock.Sqlmock
	)

	BeforeEach(func() {
		var err error
		db, dbMock, err = sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
		Expect(err).ToNot(HaveOccurred())
	})

	AfterEach(func() {
		Expect(dbMock.ExpectationsWereMet()).To(Succeed())
	})

	It("scopes search_path to public inside a committed transaction", func(ctx SpecContext) {
		// Never "$user": for the superuser that is a schema named "postgres",
		// which anyone with CREATE on the database can create.
		Expect(userObjectSearchPathSQL).To(Equal("SET LOCAL search_path TO public"))
		expectExecWithUserSearchPath(dbMock, "CREATE EXTENSION \"x\"", nil)
		Expect(execWithUserSearchPath(ctx, db, "CREATE EXTENSION \"x\"")).To(Succeed())
	})

	It("rolls back and returns the statement error unchanged", func(ctx SpecContext) {
		testErr := errors.New("boom")
		expectExecWithUserSearchPath(dbMock, "CREATE EXTENSION \"x\"", testErr)
		Expect(execWithUserSearchPath(ctx, db, "CREATE EXTENSION \"x\"")).To(Equal(testErr))
	})

	It("does not run the statement when search_path cannot be set", func(ctx SpecContext) {
		testErr := errors.New("boom")
		dbMock.ExpectBegin()
		dbMock.ExpectExec(userObjectSearchPathSQL).WillReturnError(testErr)
		dbMock.ExpectRollback()
		Expect(execWithUserSearchPath(ctx, db, "CREATE EXTENSION \"x\"")).To(Equal(testErr))
	})
})
