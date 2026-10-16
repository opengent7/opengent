-- +goose Up
ALTER TABLE agent_instances DROP CONSTRAINT agent_instances_desired_state_check;
ALTER TABLE agent_instances ADD CONSTRAINT agent_instances_desired_state_check
  CHECK (desired_state IN ('running', 'hibernated', 'stopped'));

-- +goose Down
UPDATE agent_instances SET desired_state = 'stopped' WHERE desired_state = 'hibernated';
ALTER TABLE agent_instances DROP CONSTRAINT agent_instances_desired_state_check;
ALTER TABLE agent_instances ADD CONSTRAINT agent_instances_desired_state_check
  CHECK (desired_state IN ('running', 'stopped'));
