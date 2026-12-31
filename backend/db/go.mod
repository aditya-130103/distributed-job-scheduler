module db

go 1.27.5

require github.com/stretchr/testify v1.11.1 // indirect

require (
	github.com/aditya-130103/distributed-job-scheduler/backend/storeconfig v0.0.0
	github.com/golang-migrate/migrate/v4 v4.19.1
	github.com/joho/godotenv v1.5.1
	github.com/lib/pq v1.12.3
)

replace github.com/aditya-130103/distributed-job-scheduler/backend/storeconfig => ../storeconfig
