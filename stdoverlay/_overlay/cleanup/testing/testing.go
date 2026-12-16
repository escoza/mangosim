			c.Cleanup(func() {
				mangosimCleanupID := mangosimCleanupHold()
				defer mangosimCleanupRelease(mangosimCleanupID)
				if err := removeAll(c.tempDir); err != nil {
					c.Errorf("TempDir RemoveAll cleanup: %v", err)
				}
			})
