package store

import "database/sql"

// Close before callers commit a transaction or remove archive files.
func consumeStoreRows(rows *sql.Rows, visit func(rowScanner) error) error {
	for rows.Next() {
		if err := visit(rows); err != nil {
			_ = rows.Close()
			return err
		}
	}
	readErr := rows.Err()
	closeErr := rows.Close()
	if readErr != nil {
		return readErr
	}
	return closeErr
}

func runPruneBatches(rounds int, prune func() (int64, error)) error {
	for round := 0; round < rounds; round++ {
		count, err := prune()
		if err != nil || count == 0 {
			return err
		}
	}
	return nil
}
