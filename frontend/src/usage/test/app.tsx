import { BrowserRouter, Route, Routes } from 'react-router-dom'
import { ThemeProvider } from '@/hooks/theme-provider'
import UsageArea from '@/usage/UsageArea'

/** The usage pages as the app mounts them (under /usage), for tests; set the URL first. */
export default function App() {
  return (
    <ThemeProvider>
      <BrowserRouter>
        <Routes>
          <Route path="usage/*" element={<UsageArea />} />
        </Routes>
      </BrowserRouter>
    </ThemeProvider>
  )
}
