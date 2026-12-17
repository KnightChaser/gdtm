# Google OAuth Setup Guide (`gdtm`)

`gdtm` does **not** ship with embedded Google OAuth credentials. Each user supplies their own Google Cloud **Desktop app** OAuth 2.0 client configuration.

## 1. Create a Google Cloud Project & Enable Drive API

1. Open the [Google Cloud Console](https://console.cloud.google.com/).
2. Create a new project (e.g., `gdtm-personal`) or select an existing project.
3. Navigate to **APIs & Services → Library**, search for **Google Drive API**, and click **Enable**.

## 2. Configure the OAuth Consent Screen

1. Go to **APIs & Services → OAuth consent screen**.
2. Choose **External** (or **Internal** if using Google Workspace).
3. Fill in the required app name (`gdtm`), support email, and developer contact email.
4. Add the scope:
   - `https://www.googleapis.com/auth/drive`
   > **Scope Disclosure:** `gdtm` requests the full `drive` scope because arbitrary folder browsing, upload, and download across existing My Drive folders are required. `gdtm` does not delete or modify unrelated files.
5. Under **Test users**, add your own Google account email.

## 3. Create Desktop OAuth Client Credentials

1. Go to **APIs & Services → Credentials → Create Credentials → OAuth client ID**.
2. Select **Application type: Desktop app**.
3. Click **Create**, then **Download JSON**.
4. In `gdtm`, open **Settings**, paste the downloaded JSON into **Account & OAuth**, click **Import OAuth JSON**, and then click **Sign in with Google**.

## 4. Testing-Mode Token Expiry

- If your Google Cloud OAuth consent screen is in **Testing** status, Google expires refresh tokens after **7 days**.
- When a token expires or is revoked, `gdtm` pauses active/resumed transfers and requests reconnection with the **same** Google account. Your durable checkpoints in `%LOCALAPPDATA%\gdtm` remain intact.
