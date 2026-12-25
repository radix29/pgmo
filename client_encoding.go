package pgmo

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// client_encoding.go fixes the encoding of the text a connection sends and
// reads. A Go string is UTF-8; without a client_encoding the server speaks the
// database's own, so a LATIN1 database's names and values would arrive as bytes
// that are not UTF-8, and text sent would be stored as another text.

// clientEncodingParam is the setting, and utf8Encoding and sqlASCIIEncoding the
// server's names for the two encodings that matter here.
const (
	clientEncodingParam = "client_encoding"
	utf8Encoding        = "UTF8"
	sqlASCIIEncoding    = "SQL_ASCII"
)

// UseUTF8 makes a connection built from cfg speak UTF-8 whatever its database's
// encoding, the server converting: a character the database cannot hold is its
// error (22P05). A client_encoding cfg already has is kept, but for libpq's
// "auto", which the server does not know.
//
// A SQL_ASCII database declares no encoding, so there is nothing to convert
// from: the server would refuse to send any value that is not valid UTF-8, and
// a listing holding one such name would fail whole. Its text passes through as
// it is stored, as it does without UseUTF8.
//
// Connect sets it on the configuration it builds. A pool given to NewServer
// keeps its own configuration, and so does what pgmo opens from it; call
// UseUTF8 on its pgxpool.Config.ConnConfig.Config before opening it to get the
// same behaviour, as with UseCancelRequests.
func UseUTF8(cfg *pgconn.Config) {
	for k, v := range cfg.RuntimeParams {
		if !strings.EqualFold(k, clientEncodingParam) {
			continue
		}
		if v != "auto" {
			return
		}
		delete(cfg.RuntimeParams, k)
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams[clientEncodingParam] = utf8Encoding
	configured := cfg.AfterConnect
	cfg.AfterConnect = func(ctx context.Context, c *pgconn.PgConn) error {
		if c.ParameterStatus("server_encoding") == sqlASCIIEncoding {
			if err := c.Exec(ctx, "SET "+clientEncodingParam+" = "+sqlASCIIEncoding).Close(); err != nil {
				return fmt.Errorf("set %s: %w", clientEncodingParam, err)
			}
		}
		if configured != nil {
			return configured(ctx, c)
		}
		return nil
	}
}
