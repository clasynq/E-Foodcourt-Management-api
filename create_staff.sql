INSERT INTO staff_members (id, name, email, phone, password, role, is_active, created_at)
VALUES (
    gen_random_uuid(),
    'surajit', 
    's@example.com', 
    '898989',
    '$2a$10$WfJFIh1NcLbZwDZ/RfexOOEflFZtagt.AXrVR32Q1FHj./DBtmn6.', 
    'MANAGER', 
    true,
    NOW()
);