---
section: fixed
---
- **Wake held signal waits on the receiving worker (cleat#4302).** A fresh HTTP signal delivery prompts the local hold for the recipient run to recheck the store immediately. PostgreSQL notifications prompt rechecks across workers, and periodic polling covers missed wakeups on every database.
