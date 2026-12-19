import { useEffect, useState, type FormEvent } from 'react';

export interface PaginationBarProps {
  page: number;
  totalPages: number;
  totalItems: number;
  pageSize: number;
  onPageChange: (nextPage: number) => void;
}

export function PaginationBar({
  page,
  totalPages,
  totalItems,
  pageSize,
  onPageChange,
}: PaginationBarProps) {
  const [jumpInput, setJumpInput] = useState(String(page));

  useEffect(() => {
    setJumpInput(String(page));
  }, [page]);

  if (totalPages <= 1) {
    return null;
  }

  const safePage = Math.min(Math.max(1, page), totalPages);
  const startItem = (safePage - 1) * pageSize + 1;
  const endItem = Math.min(totalItems, safePage * pageSize);

  const handleJumpSubmit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const parsed = Number.parseInt(jumpInput.trim(), 10);
    if (!Number.isFinite(parsed)) {
      setJumpInput(String(safePage));
      return;
    }
    const clamped = Math.min(Math.max(1, parsed), totalPages);
    setJumpInput(String(clamped));
    if (clamped !== safePage) {
      onPageChange(clamped);
    }
  };

  return (
    <div className="pagination-bar" role="navigation" aria-label="Pagination">
      <span className="pagination-info muted">
        Showing {startItem}–{endItem} of {totalItems}
      </span>
      <div className="pagination-controls">
        <button
          type="button"
          className="btn-secondary btn-compact"
          disabled={safePage <= 1}
          onClick={() => onPageChange(1)}
        >
          First
        </button>
        <button
          type="button"
          className="btn-secondary btn-compact"
          disabled={safePage <= 1}
          onClick={() => onPageChange(safePage - 1)}
        >
          Prev
        </button>
        <form className="pagination-jump" onSubmit={handleJumpSubmit}>
          <span className="muted">Page</span>
          <input
            type="number"
            min={1}
            max={totalPages}
            value={jumpInput}
            onChange={(e) => setJumpInput(e.target.value)}
            aria-label="Page number"
          />
          <span className="muted">/ {totalPages}</span>
          <button type="submit" className="btn-secondary btn-compact">
            Go
          </button>
        </form>
        <button
          type="button"
          className="btn-secondary btn-compact"
          disabled={safePage >= totalPages}
          onClick={() => onPageChange(safePage + 1)}
        >
          Next
        </button>
        <button
          type="button"
          className="btn-secondary btn-compact"
          disabled={safePage >= totalPages}
          onClick={() => onPageChange(totalPages)}
        >
          Last
        </button>
      </div>
    </div>
  );
}
