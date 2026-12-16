import { useEffect, useState } from 'react'

export type Profile = 'full' | 'lean'

const KEY = 'litegate_profile'

function read(): Profile {
  try {
    return localStorage.getItem(KEY) === 'lean' ? 'lean' : 'full'
  } catch {
    return 'full'
  }
}

function write(profile: Profile) {
  try {
    localStorage.setItem(KEY, profile)
  } catch {
    // Storage may be unavailable; the current tab still updates.
  }
  window.dispatchEvent(new Event('litegate-profile'))
}

/** Console profile: "lean" only hides navigation entries, never API endpoints. */
export function useProfile() {
  const [profile, setProfile] = useState<Profile>(read)
  useEffect(() => {
    const onChange = () => setProfile(read())
    window.addEventListener('litegate-profile', onChange)
    return () => window.removeEventListener('litegate-profile', onChange)
  }, [])
  return [profile, (next: Profile) => write(next)] as const
}
