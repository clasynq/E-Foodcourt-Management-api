package main

import (
	"fmt"
	"log"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func main() {
	connStr := "postgres://postgres:suro1234@localhost:5432/foodcourt_wallet?sslmode=disable"
	db, err := gorm.Open(postgres.Open(connStr), &gorm.Config{})
	if err != nil {
		log.Fatalf("Failed to connect: %v", err)
	}

	// 1. Update Arindam Roy
	err = db.Exec(`
		UPDATE student_wallet_accounts 
		SET student_id = 'BWU/BTA/23/039', rfid_card_id = 'BWU/BTA/23/039', name = 'Arindam Roy'
		WHERE email = 'arindam@dinesynq.com' OR student_id = 'STU-2026-001'
	`).Error
	if err != nil {
		log.Printf("Error updating Arindam: %v", err)
	} else {
		fmt.Println("Successfully updated Arindam Roy.")
	}

	// 2. Update Surajit Sutradhar
	err = db.Exec(`
		UPDATE student_wallet_accounts 
		SET student_id = 'BWU/BTA/23/055', rfid_card_id = 'BWU/BTA/23/055', name = 'Surajit Sutradhar'
		WHERE email = 'surajitsutradhar010@gmail.com' OR student_id = 'STU-SURAJITSUTRADHAR010'
	`).Error
	if err != nil {
		log.Printf("Error updating Surajit: %v", err)
	} else {
		fmt.Println("Successfully updated Surajit Sutradhar.")
	}
}
