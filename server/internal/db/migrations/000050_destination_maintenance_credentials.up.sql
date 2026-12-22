-- Migration: 000050_destination_maintenance_credentials
-- destinations.maintenance_credentials is an optional second credential set
-- (JSON, encrypted like credentials), the one allowed to delete from the
-- repository (ADR 0030). Only the jobs of the maintenance agent (retention
-- sweeps, integrity checks, repairs) receive it; backups keep the credentials
-- column.
--
-- It is empty for every existing destination, so every job keeps using the
-- one credential set it uses today.
ALTER TABLE destinations ADD COLUMN maintenance_credentials TEXT NOT NULL DEFAULT '';
