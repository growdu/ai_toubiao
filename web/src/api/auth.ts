import api from './client'
import { decodeJWT } from '../lib/jwt'

export interface LoginRequest {
  tenant_slug: string
  email: string
  password: string
}

export interface LoginResponse {
  access_token: string
  refresh_token: string
  expires_in: number
  token_type: string
  user: {
    id: string
    email: string
    role: string
  }
}

export interface RegisterRequest {
  tenant_name: string
  tenant_slug: string
  email: string
  password: string
  initial_plan: string
}

export interface RegisterResponse {
  access_token: string
  refresh_token: string
  expires_in: number
  token_type: string
  tenant: { id: string; name: string; slug: string; plan: string }
  user: { id: string; email: string; role: string }
}

export const authApi = {
  login: (data: LoginRequest) => api.post<LoginResponse>('/auth/login', data),

  register: (data: RegisterRequest) => api.post<RegisterResponse>('/auth/register', data),

  // extractAuthInfo pulls the token pair, user_id and tenant_id out of an
  // auth response. tenant_id is decoded from the JWT claims because the
  // backend doesn't include it as a top-level field.
  //
  // refresh_token MUST be carried through to the auth store: the 401
  // interceptor in api/client.ts can only renew an expired access token
  // when the store holds a refresh token. Dropping it here silently
  // disables token refresh for the whole session — the user just gets
  // logged out the first time their access token expires.
  extractAuthInfo: (res: { data: LoginResponse | RegisterResponse }) => {
    const token = res.data.access_token
    const claims = decodeJWT(token)
    return {
      token,
      refreshToken: res.data.refresh_token,
      userId: res.data.user.id,
      tenantId: (claims.tenant_id as string) || '',
    }
  },
}
