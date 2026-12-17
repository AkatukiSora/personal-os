env "migration" {
  url = getenv("PERSONAL_OS_MIGRATOR_DSN")

  migration {
    dir = "file://migrations"
  }
}
