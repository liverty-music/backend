// Package dbprivilege works out from the code which PostgreSQL privileges each
// backend process needs and compares them with the privileges the migrations
// grant its role (OpenSpec change grant-each-process-only-what-it-uses, design
// decision 6). It is used by tests only.
//
// The need is derived in two steps. [Program.Reach] follows the calls from the
// start of a process and collects the text of every statement it passes to
// pgx. [Needs] has PostgreSQL plan each statement and reads from the plan the
// privileges it will check.
package dbprivilege
