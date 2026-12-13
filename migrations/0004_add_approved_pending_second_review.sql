-- Add APPROVED_PENDING_SECOND_REVIEW status to withdrawal_status enum for Phase 9b (two-approver workflow)
ALTER TYPE withdrawal_status ADD VALUE 'APPROVED_PENDING_SECOND_REVIEW';
